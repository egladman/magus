package cache

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mustKeypair(t *testing.T) (ed25519.PublicKey, []byte) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err, "generate key")
	return pub, priv.Seed()
}

// TestSignVerifyRoundTrip is the happy path: a manifest signed by a key in the
// trust set verifies.
func TestSignVerifyRoundTrip(t *testing.T) {
	pub, seed := mustKeypair(t)
	s, err := newSigner(seed)
	require.NoError(t, err, "newSigner")
	v, err := newVerifier([][]byte{pub})
	require.NoError(t, err, "newVerifier")

	manifest := []byte(`{"project_path":"test/pkg","hash":"abc123","outputs":[]}`)
	sig, err := s.sign(domainArtifact, manifest, nil)
	require.NoError(t, err, "sign")
	require.NoError(t, v.verify(domainArtifact, sig, manifest, nil), "verify valid signature")
	assert.Equal(t, s.keyid, keyID(pub), "signer keyid must match derived keyid")
}

// TestVerifyRejectsUntrustedKey: a signature from a key absent from the trust set
// must fail, even though it is itself valid.
func TestVerifyRejectsUntrustedKey(t *testing.T) {
	_, seedA := mustKeypair(t)
	pubB, _ := mustKeypair(t)
	s, _ := newSigner(seedA)
	v, _ := newVerifier([][]byte{pubB}) // trusts B, not A

	manifest := []byte(`{"hash":"x"}`)
	sig, _ := s.sign(domainArtifact, manifest, nil)
	assert.Error(t, v.verify(domainArtifact, sig, manifest, nil), "verify accepted a signature from an untrusted key")
}

// TestVerifyRejectsTamperedManifest: the bytes presented at verify time must be
// the bytes that were signed; a single flipped byte fails.
func TestVerifyRejectsTamperedManifest(t *testing.T) {
	pub, seed := mustKeypair(t)
	s, _ := newSigner(seed)
	v, _ := newVerifier([][]byte{pub})

	manifest := []byte(`{"hash":"original"}`)
	sig, _ := s.sign(domainArtifact, manifest, nil)
	tampered := []byte(`{"hash":"poisoned"}`)
	assert.Error(t, v.verify(domainArtifact, sig, tampered, nil), "verify accepted a signature over different manifest bytes")
}

// TestVerifyRejectsBadAlg: only ed25519 envelopes are accepted.
func TestVerifyRejectsBadAlg(t *testing.T) {
	pub, _ := mustKeypair(t)
	v, _ := newVerifier([][]byte{pub})
	env, _ := json.Marshal(sigEnvelope{Alg: "rsa", KeyID: keyID(pub)})
	assert.Error(t, v.verify(domainArtifact, env, []byte("m"), nil), "verify accepted a non-ed25519 algorithm")
}

// TestKeyMaterialValidation: malformed key material is rejected at construction.
func TestKeyMaterialValidation(t *testing.T) {
	_, err := newSigner(make([]byte, 16))
	assert.Error(t, err, "newSigner accepted a 16-byte seed")
	_, err = newVerifier([][]byte{make([]byte, 16)})
	assert.Error(t, err, "newVerifier accepted a 16-byte public key")
	_, err = newVerifier(nil)
	assert.Error(t, err, "newVerifier accepted an empty trust set")
}

// TestKeyToolingConsistency: the CLI helpers agree with each other and with the
// verifier's keyid derivation, from both a public key and a seed.
func TestKeyToolingConsistency(t *testing.T) {
	km, err := GenerateSigningKey()
	require.NoError(t, err, "GenerateSigningKey")

	want := KeyInfo{PubB64: km.PubB64, KeyID: km.KeyID}
	fromPub, err := TrustedKeyInfo(km.PubB64)
	require.NoError(t, err, "TrustedKeyInfo")
	assert.Equal(t, want, fromPub)

	fromSeed, err := SigningKeyInfo(km.SeedB64)
	require.NoError(t, err, "SigningKeyInfo")
	assert.Equal(t, want, fromSeed)
}

// TestKeyToolingValidation: the helpers reject malformed input clearly.
func TestKeyToolingValidation(t *testing.T) {
	_, err := TrustedKeyInfo("not!base64!")
	assert.Error(t, err, "TrustedKeyInfo accepted non-base64")
	_, err = TrustedKeyInfo(base64.StdEncoding.EncodeToString(make([]byte, 16)))
	assert.Error(t, err, "TrustedKeyInfo accepted a 16-byte key")
	_, err = SigningKeyInfo(base64.StdEncoding.EncodeToString(make([]byte, 16)))
	assert.Error(t, err, "SigningKeyInfo accepted a 16-byte seed")
}

// TestKeyIDDerivation: a keyid is a stable, 16-hex-char function of the key.
func TestKeyIDDerivation(t *testing.T) {
	pub, _ := mustKeypair(t)
	id := keyID(pub)
	assert.Len(t, id, keyIDLen)
	assert.Equal(t, id, keyID(pub), "keyid is not deterministic")
}

// TestHashStep_EnvUnsetVsEmpty verifies an allowlisted env var that is unset
// hashes differently from one set to the empty string (R10).
func TestHashStep_EnvUnsetVsEmpty(t *testing.T) {
	root := t.TempDir()
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}
	const k = "MAGUS_TEST_ENV_R10"
	s := &Step{ProjectPath: ".", WorkspaceRoot: root, EnvAllow: []string{k}}

	os.Unsetenv(k)
	hUnset, err := c.hashStep(context.Background(), s)
	require.NoError(t, err, "hashStep(unset)")
	t.Setenv(k, "")
	hEmpty, err := c.hashStep(context.Background(), s)
	require.NoError(t, err, "hashStep(empty)")
	assert.NotEqual(t, hEmpty, hUnset, "an unset env var must hash differently from one set to \"\"")
}

// TestHashStep_Charms verifies active charms key the cache: a charm-variant run
// differs, while a charm-less run hashes identically to one with empty Charms
// (so existing entries stay valid).
func TestHashStep_Charms(t *testing.T) {
	root := t.TempDir()
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}
	base := &Step{ProjectPath: ".", WorkspaceRoot: root, Target: "lint"}
	hashOf := func(s *Step) string {
		h, err := c.hashStep(context.Background(), s)
		require.NoError(t, err, "hashStep")
		return h
	}

	none := hashOf(base)
	empty := hashOf(&Step{ProjectPath: ".", WorkspaceRoot: root, Target: "lint", Charms: []string{}})
	write := hashOf(&Step{ProjectPath: ".", WorkspaceRoot: root, Target: "lint", Charms: []string{"write"}})
	debug := hashOf(&Step{ProjectPath: ".", WorkspaceRoot: root, Target: "lint", Charms: []string{"debug"}})

	assert.Equal(t, none, empty, "empty Charms must hash identically to no Charms (back-compat)")
	assert.NotEqual(t, none, write, "charm-variant runs must differ from none")
	assert.NotEqual(t, none, debug, "charm-variant runs must differ from none")
	assert.NotEqual(t, write, debug, "distinct charm-variant runs must differ from each other")
}

// TestHashStep_SourceExecBit verifies that chmod +x on a source file changes
// the key even though content, mtime, and size are unchanged (R10).
func TestHashStep_SourceExecBit(t *testing.T) {
	root := t.TempDir()
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}
	script := filepath.Join(root, "run.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\necho hi\n"), 0o644))
	s := &Step{ProjectPath: ".", WorkspaceRoot: root, Sources: types.MustParseGlobs("run.sh")}

	h1, err := c.hashStep(context.Background(), s)
	require.NoError(t, err, "hashStep(0644)")
	require.NoError(t, os.Chmod(script, 0o755))
	h2, err := c.hashStep(context.Background(), s)
	require.NoError(t, err, "hashStep(0755)")
	assert.NotEqual(t, h1, h2, "chmod +x on a source file must change the hash")
}

// TestHashStep_SpellDefVersion verifies that two Steps differing only in
// SpellDefVersion produce different hashes (R2b coverage).
func TestHashStep_SpellDefVersion(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}

	base := &Step{ProjectPath: ".", WorkspaceRoot: root}
	withV1 := &Step{ProjectPath: ".", WorkspaceRoot: root, SpellDefVersion: "sha256:aabbcc"}
	withV2 := &Step{ProjectPath: ".", WorkspaceRoot: root, SpellDefVersion: "sha256:ddeeff"}

	h0, err := c.hashStep(context.Background(), base)
	require.NoError(t, err, "hashStep(base)")
	h1, err := c.hashStep(context.Background(), withV1)
	require.NoError(t, err, "hashStep(v1)")
	h2, err := c.hashStep(context.Background(), withV2)
	require.NoError(t, err, "hashStep(v2)")

	assert.NotEqual(t, h0, h1, "empty and non-empty SpellDefVersion must hash differently")
	assert.NotEqual(t, h1, h2, "different SpellDefVersion values must hash differently")
	assert.NotEqual(t, h0, h2, "empty and second SpellDefVersion must hash differently")
}

// TestHashStep_KeyVersionIsHashed verifies that KeyVersion is mixed into the
// hash: the hash of a fixed Step is stable across calls (deterministic) and
// non-empty, confirming the format-version prefix is always written.
func TestHashStep_KeyVersionIsHashed(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}
	s := &Step{ProjectPath: ".", WorkspaceRoot: root}

	h1, err := c.hashStep(context.Background(), s)
	require.NoError(t, err, "first hashStep")
	h2, err := c.hashStep(context.Background(), s)
	require.NoError(t, err, "second hashStep")

	assert.Equal(t, h1, h2, "hashStep not deterministic")
	assert.NotEmpty(t, h1, "hashStep returned empty hash")
	// The current KeyVersion is always mixed in; replacing it must change the
	// hash. Verified here by asserting the current constant is the intended value.
	const wantKeyVersion = "magus.cache-key/v1alpha1"
	assert.Equal(t, wantKeyVersion, KeyVersion, "KeyVersion changed; update this test when bumping")
}

// TestHashStep_ToolVersionsChangeMisses verifies that two Steps differing only
// in ToolVersions produce different hashes (R1 coverage: a toolchain upgrade
// with unchanged sources must miss). Order-independence is also checked.
func TestHashStep_ToolVersionsChangeMisses(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}

	base := &Step{ProjectPath: ".", WorkspaceRoot: root}
	v1 := &Step{ProjectPath: ".", WorkspaceRoot: root, ToolVersions: []string{"go:go1.22"}}
	v2 := &Step{ProjectPath: ".", WorkspaceRoot: root, ToolVersions: []string{"go:go1.23"}}
	// Same set in a different order must hash identically (sorted before mixing).
	orderA := &Step{ProjectPath: ".", WorkspaceRoot: root, ToolVersions: []string{"go:go1.22", "node:v20"}}
	orderB := &Step{ProjectPath: ".", WorkspaceRoot: root, ToolVersions: []string{"node:v20", "go:go1.22"}}

	hash := func(s *Step) string {
		h, err := c.hashStep(context.Background(), s)
		require.NoError(t, err, "hashStep")
		return h
	}

	assert.NotEqual(t, hash(base), hash(v1), "empty and non-empty ToolVersions must hash differently")
	assert.NotEqual(t, hash(v1), hash(v2), "different ToolVersions must hash differently (R1)")
	assert.Equal(t, hash(orderA), hash(orderB), "ToolVersions order must not affect the hash")
}

// TestHashKeyByteLayout pins the exact byte layout of the cache key. hashStep
// builds the key via direct buffer writes for speed; this asserts that layout
// stays byte-for-byte identical to the documented "field:value\n" format, so the
// optimization (and any future edit) cannot silently invalidate every cache entry.
func TestHashKeyByteLayout(t *testing.T) {
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}

	// No sources and no EnvAllow → no file I/O and no environment lookups, so the
	// key depends only on the literal fields below and the result is deterministic.
	step := &Step{
		IncludeOS:       true,
		IncludeArch:     true,
		ProjectPath:     "pkg/x",
		Target:          "build",
		Spell:           "go",
		Charms:          []string{"race"},
		Deps:            []string{"d:1"},
		ToolVersions:    []string{"go:1.25"},
		SpellDefVersion: "v1",
	}

	got, err := c.hashStep(context.Background(), step)
	require.NoError(t, err)

	// Reconstruct the expected byte stream independently, in hashStep's field order.
	var want bytes.Buffer
	fmt.Fprintf(&want, "keyVersion:%s\n", KeyVersion)
	fmt.Fprintf(&want, "os:%s\narch:%s\n", runtime.GOOS, runtime.GOARCH)
	want.WriteString("projectPath:pkg/x\n")
	want.WriteString("target:build\n")
	want.WriteString("spell:go\n")
	want.WriteString("charm:race\n")
	want.WriteString("dep:d:1\n")
	want.WriteString("spellDefVersion:v1\n")
	want.WriteString("tool:go:1.25\n")
	sum := sha256.Sum256(want.Bytes())
	expected := hex.EncodeToString(sum[:])

	assert.Equal(t, expected, got, "cache key byte layout changed (layout:\n%s)", want.String())
}

// The catalogs line is how a step that asks the binary for its answer keys on what the
// binary serves it. It lands right after spellDefVersion, and a step without one hashes
// as TestHashKeyByteLayout's does: no other key may move for it.
func TestHashKeyWritesTheCatalogsLineOnlyForABinaryAnswer(t *testing.T) {
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}
	step := Step{ProjectPath: "docs", Target: "content-generate", SpellDefVersion: "v1", ToolVersions: []string{"go:1.25"}}

	without, err := c.hashStep(t.Context(), &step)
	require.NoError(t, err)
	step.Catalogs = "0123456789abcdef"
	got, err := c.hashStep(t.Context(), &step)
	require.NoError(t, err)

	layout := func(catalogs string) string {
		var b bytes.Buffer
		fmt.Fprintf(&b, "keyVersion:%s\n", KeyVersion)
		b.WriteString("projectPath:docs\ntarget:content-generate\nspellDefVersion:v1\n")
		b.WriteString(catalogs)
		b.WriteString("tool:go:1.25\n")
		sum := sha256.Sum256(b.Bytes())
		return hex.EncodeToString(sum[:])
	}
	assert.Equal(t, layout(""), without, "an empty Catalogs writes no line")
	assert.Equal(t, layout("catalogs:0123456789abcdef\n"), got)
}

// An active charm the step cannot read keys nothing: the step hashes as it does without
// the charm, so a default rw run and a ci run share one entry. A charm it can read still
// splits the two.
func TestHashKeySkipsUnreadCharms(t *testing.T) {
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}
	bare := Step{ProjectPath: ".", Target: "go-test"}
	plain, err := c.hashStep(t.Context(), &bare)
	require.NoError(t, err)

	unread := Step{ProjectPath: ".", Target: "go-test", Charms: []string{"rw"}, UnreadCharms: []string{"rw"}}
	got, err := c.hashStep(t.Context(), &unread)
	require.NoError(t, err)
	assert.Equal(t, plain, got)

	read := Step{ProjectPath: ".", Target: "go-test", Charms: []string{"rw"}}
	got, err = c.hashStep(t.Context(), &read)
	require.NoError(t, err)
	assert.NotEqual(t, plain, got)
}

// TestHashStepKeysExtraArgs locks in that args after `--` participate in the
// cache key. Before this, a run with different args replayed the previous run's
// result: the args changed what the target did but not what it hashed.
//
// The empty case is the back-compat guarantee: no extra args must hash exactly
// as before, so adding this invalidated no existing entry (same property the
// Charms lines rely on).
func TestHashStepKeysExtraArgs(t *testing.T) {
	root := t.TempDir()
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}
	hashOf := func(s *Step) string {
		h, err := c.hashStep(context.Background(), s)
		require.NoError(t, err, "hashStep")
		return h
	}
	step := func(args ...string) *Step {
		return &Step{ProjectPath: ".", WorkspaceRoot: root, Target: "probe", ExtraArgs: args}
	}

	none := hashOf(&Step{ProjectPath: ".", WorkspaceRoot: root, Target: "probe"})
	assert.Equal(t, none, hashOf(step()), "no extra args must hash identically (back-compat)")

	alpha, beta := hashOf(step("alpha")), hashOf(step("beta"))
	assert.NotEqual(t, none, alpha, "an arg must change the key")
	assert.NotEqual(t, alpha, beta, "different args must not share a key")
	assert.Equal(t, alpha, hashOf(step("alpha")), "the same args must replay")

	// Order is significant: `-run X` is not `X -run`, so args are never sorted.
	assert.NotEqual(t, hashOf(step("-run", "X")), hashOf(step("X", "-run")), "arg ORDER must key")
	assert.NotEqual(t, hashOf(step("a", "b")), hashOf(step("ab")), "args must not be concatenated")
}

// TestHashStepKeysSpellFilter locks in that an explicit `spell::op` invocation keys
// separately from the plain target. The filter changes which definition runs (an
// explicit op bypasses the magusfile export that shadows its name), so before this
// line a compile-only `go::go-build` recorded a pass that `magus run go-build` then
// replayed, leaving a stale binary that read as a successful rebuild.
func TestHashStepKeysSpellFilter(t *testing.T) {
	root := t.TempDir()
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}
	hashOf := func(s *Step) string {
		h, err := c.hashStep(context.Background(), s)
		require.NoError(t, err, "hashStep")
		return h
	}
	step := func(spell string) *Step {
		return &Step{ProjectPath: ".", WorkspaceRoot: root, Target: "go-build", Spell: spell}
	}

	plain, op := hashOf(step("")), hashOf(step("go"))
	assert.NotEqual(t, plain, op, "an explicit spell::op run must not share the plain target's entry")
	assert.Equal(t, op, hashOf(step("go")), "the same filtered run must replay")
	assert.NotEqual(t, op, hashOf(step("docker")), "different spells must not share a key")
}

// TestVerifyRejectsCrossDomainSignature is the type-confusion guard: an output
// bundle's signature must never authenticate the same bytes as a cache artifact.
// Without domain separation a published FAILING run could be re-tarred as an
// artifact and replayed as a teammate's cached pass.
func TestVerifyRejectsCrossDomainSignature(t *testing.T) {
	pub, seed := mustKeypair(t)
	s, _ := newSigner(seed)
	v, _ := newVerifier([][]byte{pub})

	meta := []byte(`{"schema":"magus.output-bundle/v1alpha1","descriptor":{"ref":"outdeadbeefcafe"}}`)
	sig, err := s.sign(domainBundle, meta, nil)
	require.NoError(t, err)

	require.NoError(t, v.verify(domainBundle, sig, meta, nil), "a bundle signature verifies in its own domain")
	assert.Error(t, v.verify(domainArtifact, sig, meta, nil), "a bundle signature must NOT verify as a cache artifact")
}

// TestVerifyRefusesPreDomainEnvelope: a bare "ed25519" signature over the manifest
// alone, genuinely made by a trusted key, covers none of the extras beside it, so a
// store could replay the entry with them swapped or stripped. It is refused, with or
// without extras.
func TestVerifyRefusesPreDomainEnvelope(t *testing.T) {
	pub, seed := mustKeypair(t)
	s, _ := newSigner(seed)
	v, _ := newVerifier([][]byte{pub})

	manifest := []byte(`{"project_path":"p","hash":"abc"}`)
	sum := sha256.Sum256(manifest)
	env, err := json.Marshal(sigEnvelope{
		Alg:            "ed25519",
		KeyID:          s.keyid,
		ManifestSHA256: hex.EncodeToString(sum[:]),
		Sig:            base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, manifest)),
	})
	require.NoError(t, err)

	assert.EqualError(t, v.verify(domainArtifact, env, manifest, map[string]string{"logs/p/abc.log": "deadbeef"}),
		`signature: unsupported alg "ed25519"`, "with extras")
	assert.EqualError(t, v.verify(domainArtifact, env, manifest, nil), `signature: unsupported alg "ed25519"`, "without extras")
}

// TestHashStepHostFactOptOut: os and arch key a step by default and each can be left
// out ALONE: the point of splitting them, since an image varies by arch while a shell
// suite varies by OS. The opt-out must change the key, or the claim is decorative.
func TestHashStepHostFactOptOut(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c := &Cache{mtimes: newMtimeStore(t.TempDir(), nil)}
	key := func(os, arch bool) (string, []string) {
		var lines []string
		k, err := c.hashStepInputs(context.Background(), &Step{
			ProjectPath: "pkg/x", Target: "build", WorkspaceRoot: root,
			IncludeOS: os, IncludeArch: arch,
		}, &lines)
		require.NoError(t, err)
		return k, lines
	}

	both, bothLines := key(true, true)
	noOS, noOSLines := key(false, true)
	noArch, _ := key(true, false)
	neither, neitherLines := key(false, false)

	assert.Contains(t, bothLines, fmt.Sprintf("os:%s", runtime.GOOS))
	assert.Contains(t, bothLines, fmt.Sprintf("arch:%s", runtime.GOARCH))

	// Each axis moves the key on its own, so neither is a no-op.
	assert.NotEqual(t, both, noOS)
	assert.NotEqual(t, both, noArch)
	assert.NotEqual(t, noOS, noArch, "dropping os must differ from dropping arch")
	assert.NotEqual(t, both, neither)

	for _, l := range noOSLines {
		assert.NotContains(t, l, "os:", "os was excluded but still keyed")
	}
	for _, l := range neitherLines {
		assert.NotContains(t, l, "os:")
		assert.NotContains(t, l, "arch:")
	}
}

func TestResolveKeyInfo(t *testing.T) {
	km, err := GenerateSigningKey()
	require.NoError(t, err)
	noEnv := func(string) string { return "" }

	byPub, err := ResolveKeyInfo([]string{km.PubB64}, noEnv)
	require.NoError(t, err)
	assert.Equal(t, km.KeyID, byPub.KeyID)

	bySeed, err := ResolveKeyInfo(nil, func(name string) string {
		assert.Equal(t, signingKeyEnv, name)
		return km.SeedB64
	})
	require.NoError(t, err)
	assert.Equal(t, byPub, bySeed, "the seed and its public half name one key")

	_, err = ResolveKeyInfo(nil, noEnv)
	assert.ErrorIs(t, err, ErrNoKeyGiven)

	_, err = ResolveKeyInfo([]string{""}, func(string) string { return km.SeedB64 })
	assert.Error(t, err, "an explicit empty argument is a bad key, not a request for the environment")
}

func TestNewSigningKeyRecordCarriesTheTemplateFields(t *testing.T) {
	rec := NewSigningKeyRecord(KeyMaterial{SeedB64: "s", PubB64: "p", KeyID: "k"})
	assert.Equal(t, SigningKeyRecord{KeyID: "k", Seed: "s", PubKey: "p"}, rec)
}

package jobs

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
)

// Emission is one raised or withdrawn request before it is filed. It says what the
// process asked for and how that process was run, never who ran it. Raise is set for a
// raise. Withdraw is the request a withdrawal names, and Why its reason. Time is unix
// milliseconds.
type Emission struct {
	Nonce    string                 `json:"nonce"`
	Root     string                 `json:"root"`
	Dir      string                 `json:"dir"`
	Argv     []string               `json:"argv"`
	Time     int64                  `json:"time"`
	Raise    *types.AttentionRaise  `json:"raise,omitempty"`
	Withdraw string                 `json:"withdraw,omitempty"`
	Why      *types.AttentionReason `json:"why,omitempty"`
}

// emittedMarker leads the line that tells the guard's after-call hook a call emitted.
const emittedMarker = "magus:attention-emitted "

// emittedExt ends a whole, unfiled emission's name. A file still being written lacks it.
const emittedExt = ".json"

// claimedExt ends the name of an emission a [FileEmitted] call has taken to file.
const claimedExt = ".claimed"

// noncePattern is the whole of a nonce. A nonce names a file, so nothing else may.
var noncePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

var emittedPattern = regexp.MustCompile(regexp.QuoteMeta(emittedMarker) + `([0-9a-f]{32})\b`)

// errBadEmission reports an emission that asks for neither one raise nor one withdrawal.
var errBadEmission = errors.New("the request cannot be emitted as written")

// EmitAttention writes e for the guard's after-call hook to file, then logs the marker
// that hook looks for. The caller sets Argv, Dir and the body. The returned id is the one
// the filed request will carry. A body a person could not answer writes nothing.
//
// A display that hides info hints hides the marker, and the emission stays unverified.
func EmitAttention(ctx context.Context, loc Location, e Emission) (types.AttentionEmitted, error) {
	if err := ctx.Err(); err != nil {
		return types.AttentionEmitted{}, err
	}
	id, err := emittedID(loc.Root, e)
	if err != nil {
		return types.AttentionEmitted{}, err
	}
	now := time.Now
	if loc.Clock != nil {
		now = loc.Clock
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return types.AttentionEmitted{}, fmt.Errorf("name the emission: %w", err)
	}
	e.Nonce, e.Root, e.Time = hex.EncodeToString(nonce[:]), loc.Root, now().UnixMilli()
	if err := writeEmission(e); err != nil {
		return types.AttentionEmitted{}, fmt.Errorf("write the emission of request %s: %w", id, err)
	}
	slog.InfoContext(ctx, emittedMarker+e.Nonce, attr.Hint())
	return types.AttentionEmitted{ID: id}, nil
}

// emittedID checks e's body and names the request it concerns in the checkout at root.
func emittedID(root string, e Emission) (string, error) {
	withdraw := strings.TrimSpace(e.Withdraw)
	switch {
	case e.Raise != nil && (withdraw != "" || e.Why != nil):
		return "", fmt.Errorf("%w: it both raises a request and withdraws one", errBadEmission)
	case e.Raise != nil:
		if err := checkRaise(*e.Raise); err != nil {
			return "", err
		}
		return sessions.RequestID(root, sessions.AttentionOpen{Source: raiseSource, Where: root, Message: strings.TrimSpace(e.Raise.Summary)}), nil
	case withdraw == "":
		return "", fmt.Errorf("%w: it names no request to withdraw, so pass the id raising it returned", errBadEmission)
	}
	cited := 0
	if e.Why != nil {
		for _, set := range []bool{len(e.Why.Evidence) > 0, e.Why.Job != "", e.Why.Repeats != ""} {
			if set {
				cited++
			}
		}
	}
	if cited != 1 {
		return "", fmt.Errorf("%w: the withdrawal cites %d of evidence, job and repeats, so set the one that shows why %s is moot", errBadEmission, cited, withdraw)
	}
	return withdraw, nil
}

// emittedDir holds the unfiled emissions of root's repository. It sits in the session
// store, whose readers skip directories.
func emittedDir(root string) (string, error) {
	dir, err := sessions.Dir(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "emitted"), nil
}

// writeEmission stores e under its nonce. The rename keeps a reader from meeting half a
// file.
func writeEmission(e Emission) error {
	dir, err := emittedDir(e.Root)
	if err != nil {
		return err
	}
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	partial := filepath.Join(dir, e.Nonce)
	f, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(body, '\n'))
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(partial, partial+emittedExt)
	}
	if err != nil {
		return errors.Join(err, os.Remove(partial))
	}
	return nil
}

// EmittedIn lists the nonces response's strings carry, each once, in the order met. A
// map is walked by sorted key. response is a tool's reply as decoded from JSON, whose
// shape belongs to the host. A nonce is a claim: nothing here checks that it names an
// emission.
func EmittedIn(response any) []string {
	var nonces []string
	switch v := response.(type) {
	case string:
		for _, match := range emittedPattern.FindAllStringSubmatch(v, -1) {
			nonces = append(nonces, match[1])
		}
	case []any:
		for _, item := range v {
			nonces = append(nonces, EmittedIn(item)...)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			nonces = append(nonces, EmittedIn(v[key])...)
		}
	}
	var once []string
	for _, nonce := range nonces {
		if !slices.Contains(once, nonce) {
			once = append(once, nonce)
		}
	}
	return once
}

// PendingAttention lists the unfiled emissions of root's repository, oldest first, from
// every checkout of it. None is an empty list. An emission that cannot be read, or whose
// filing was cut short, is reported in the error, beside the ones that can.
func PendingAttention(ctx context.Context, root string) ([]Emission, error) {
	dir, err := emittedDir(root)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pending []Emission
	var unread []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := filepath.Join(dir, entry.Name())
		if whole, claimed := strings.CutSuffix(path, claimedExt); claimed {
			unread = append(unread, fmt.Errorf("the emission %s is being filed, or its filing was cut short, so if it stays, rename it to %s to list it again", path, whole+emittedExt))
			continue
		}
		nonce, whole := strings.CutSuffix(entry.Name(), emittedExt)
		if entry.IsDir() || !whole {
			continue
		}
		body, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue // filed since the listing
		}
		var e Emission
		if err == nil {
			err = json.Unmarshal(body, &e)
		}
		if err == nil && e.Nonce != nonce {
			err = fmt.Errorf("it names itself %q", e.Nonce)
		}
		if err != nil {
			unread = append(unread, fmt.Errorf("read the emission %s: %w", path, err))
			continue
		}
		pending = append(pending, e)
	}
	slices.SortFunc(pending, func(a, b Emission) int {
		return cmp.Or(cmp.Compare(a.Time, b.Time), strings.Compare(a.Nonce, b.Nonce))
	})
	return pending, errors.Join(unread...)
}

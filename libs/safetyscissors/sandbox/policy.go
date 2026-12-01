package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
)

// Bind is one path a policy exposes to a confined child, and the rights it carries.
type Bind struct {
	// Path is resolved through its symlinks when the policy is built; a relative
	// path is resolved against the working directory.
	Path string
	// Mode is ro, rw, rx or rwx (see filesystem.ModeRule). Empty is ro.
	Mode string
	// Create makes Path as a directory when it is missing and Mode writes.
	Create bool
}

// Mode decides a child the host cannot confine.
type Mode int

const (
	// Required refuses to start a child the host cannot confine. The zero Mode.
	Required Mode = iota
	// BestEffort starts it unconfined, under whatever checks the caller runs itself.
	BestEffort
)

// String names m: required or best-effort.
func (m Mode) String() string {
	switch m {
	case Required:
		return "required"
	case BestEffort:
		return "best-effort"
	}
	return fmt.Sprintf("mode(%d)", int(m))
}

// Policy is immutable and safe for concurrent use. A nil policy is refused.
// It confines a child's path access only, not its environment or network.
type Policy struct {
	rules     filesystem.Ruleset
	mode      Mode
	lease     string
	leaseFrom job.LeaseSource
	// probe reports the host's confinement level; nil asks the host (see defaultProbe).
	probe func() (int, error)
	// unconfined hears each BestEffort child Command starts unconfined.
	unconfined func(context.Context, error)
	// launcher is argv[0] of the launcher Command starts on Linux.
	launcher string
}

// Config is what [New] compiles a Policy from. Binds are the paths a confined child may
// reach; none confines it to nothing.
type Config struct {
	Binds []Bind

	mode       Mode
	unconfined func(context.Context, error)
	launcher   string
	lease      string
	leaseFrom  job.LeaseSource
	probe      func() (int, error)
	errs       []error
}

// Option adjusts a [Config] before [New] or [Relaunch] reads it. An invalid value
// records an *[OptionError], so the construction is refused.
type Option func(*Config)

func (c *Config) fail(option, problem string) {
	c.errs = append(c.errs, &OptionError{Option: option, Problem: problem})
}

// WithMode sets what Command does on a host that cannot confine a child. New refuses
// BestEffort without [WithUnconfined], so no child runs unconfined unheard. Any other
// Mode is an *[OptionError].
func WithMode(m Mode) Option {
	return func(c *Config) {
		if m != Required && m != BestEffort {
			c.fail("WithMode", fmt.Sprintf("%s is not a mode", m))
			return
		}
		c.mode = m
	}
}

// WithUnconfined has fn hear each child a BestEffort Command runs unconfined, with the
// *UnconfinedError saying why. fn runs on the calling goroutine with Command's ctx,
// before Command returns. A nil fn is an *[OptionError].
func WithUnconfined(fn func(context.Context, error)) Option {
	return func(c *Config) {
		if fn == nil {
			c.fail("WithUnconfined", "nil function")
			return
		}
		c.unconfined = fn
	}
}

const defaultLauncherName = "safetyscissors-sandbox-launch"

// WithLauncherName sets argv[0] of the Linux launcher, so a process listing names the
// caller's tool. Pass the same name to Command's policy and Relaunch. The default is
// safetyscissors-sandbox-launch. An empty name is an *[OptionError].
func WithLauncherName(name string) Option {
	return func(c *Config) {
		if name == "" {
			c.fail("WithLauncherName", "the name is empty")
			return
		}
		c.launcher = name
	}
}

// WithLease names the job lease whose boundary the binds are, and the source that
// answered it, for DeniedError. An empty id is an *[OptionError].
func WithLease(id string, from job.LeaseSource) Option {
	return func(c *Config) {
		if id == "" {
			c.fail("WithLease", "empty lease id")
			return
		}
		c.lease, c.leaseFrom = id, from
	}
}

// WithKernelProbe replaces the host probe, for tests. probe reports the host's level
// as [Probe] does. A nil probe is an *[OptionError].
func WithKernelProbe(probe func() (int, error)) Option {
	return func(c *Config) {
		if probe == nil {
			c.fail("WithKernelProbe", "nil function")
			return
		}
		c.probe = probe
	}
}

func (c *Config) launcherName() string { return cmp.Or(c.launcher, defaultLauncherName) }

// New compiles cfg's Binds into a Policy. A Bind with an unknown Mode or an empty Path
// is an error, so a typo cannot grant more or less than meant.
//
// It fails with every problem found, joined: an [*OptionError] for each refused option
// and for a BestEffort mode without [WithUnconfined], and the bind errors.
func New(cfg Config, opts ...Option) (*Policy, error) {
	for _, o := range opts {
		o(&cfg)
	}
	errs := cfg.errs
	if cfg.mode == BestEffort && cfg.unconfined == nil {
		errs = append(errs, &OptionError{Option: "WithMode(BestEffort)", Problem: "it needs WithUnconfined to hear each child that runs unconfined"})
	}
	rules, err := compile(cfg.Binds)
	if err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return &Policy{
		rules:      filesystem.Ruleset{Rules: rules},
		mode:       cfg.mode,
		lease:      cfg.lease,
		leaseFrom:  cfg.leaseFrom,
		probe:      cfg.probe,
		unconfined: cfg.unconfined,
		launcher:   cfg.launcherName(),
	}, nil
}

func compile(binds []Bind) ([]filesystem.Rule, error) {
	var errs []error
	rules := make([]filesystem.Rule, 0, len(binds))
	for _, b := range binds {
		if b.Path == "" {
			errs = append(errs, fmt.Errorf("bind %d: empty path", len(rules)+len(errs)))
			continue
		}
		r, err := filesystem.ModeRule(b.Mode)
		if err != nil {
			errs = append(errs, fmt.Errorf("bind %s: %w", b.Path, err))
			continue
		}
		r.Path = filesystem.ResolveRulePath(b.Path)
		r.Create = b.Create && r.Write
		rules = append(rules, r)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("sandbox: %w", errors.Join(errs...))
	}
	return rules, nil
}

// Rules returns a copy of the compiled rules, in bind order.
func (p *Policy) Rules() []filesystem.Rule {
	if p == nil {
		return nil
	}
	return slices.Clone(p.rules.Rules)
}

// Lease reports the job lease the policy was narrowed to and its source; "" for none.
func (p *Policy) Lease() (string, job.LeaseSource) {
	if p == nil {
		return "", ""
	}
	return p.lease, p.leaseFrom
}

// Check reports whether p permits access to path, resolved through its symlinks
// first. A refusal is a *DeniedError wrapping filesystem.ErrDenied; a nil p is a
// *[NilPolicyError].
func (p *Policy) Check(access filesystem.Access, path string) error {
	if p == nil {
		return &NilPolicyError{Op: "Check"}
	}
	if err := p.rules.Check(path, access); err != nil {
		return &DeniedError{Access: access, Path: path, Lease: p.lease, LeaseFrom: p.leaseFrom, Err: err}
	}
	return nil
}

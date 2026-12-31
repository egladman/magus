package watch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/unix"
)

// One recursive FSEvents stream covers all roots. kqueue would hold a vnode
// descriptor for every file for the lifetime of each watcher.
type streamAPI struct {
	newString  func(uintptr, string, uint32) uintptr
	newArray   func(uintptr, *uintptr, int, uintptr) uintptr
	release    func(uintptr)
	newQueue   func(string, uintptr) uintptr
	freeQueue  func(uintptr)
	create     func(uintptr, uintptr, *[5]uintptr, uintptr, uint64, float64, uint32) uintptr
	setQueue   func(uintptr, uintptr)
	start      func(uintptr) bool
	stop       func(uintptr)
	invalidate func(uintptr)
	free       func(uintptr)
	callback   uintptr
}

// Share one permanent purego trampoline. Only integer tokens cross the
// FSEventStreamContext boundary, so native code retains no Go pointers.
var (
	streams sync.Map
	nextID  atomic.Uintptr
	loadAPI = sync.OnceValues(openAPI)
)

func openAPI() (*streamAPI, error) {
	const framework = "/System/Library/Frameworks/CoreServices.framework/CoreServices"
	if _, err := purego.Dlopen(framework, purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
		return nil, err
	}
	a := &streamAPI{}
	for name, dst := range map[string]any{
		"CFStringCreateWithCString":     &a.newString,
		"CFArrayCreate":                 &a.newArray,
		"CFRelease":                     &a.release,
		"dispatch_queue_create":         &a.newQueue,
		"dispatch_release":              &a.freeQueue,
		"FSEventStreamCreate":           &a.create,
		"FSEventStreamSetDispatchQueue": &a.setQueue,
		"FSEventStreamStart":            &a.start,
		"FSEventStreamStop":             &a.stop,
		"FSEventStreamInvalidate":       &a.invalidate,
		"FSEventStreamRelease":          &a.free,
	} {
		ptr, err := purego.Dlsym(purego.RTLD_DEFAULT, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		purego.RegisterFunc(dst, ptr)
	}
	a.callback = purego.NewCallback(receiveEvents)
	return a, nil
}

type streamEvent struct {
	path  string
	flags uint32
}

func receiveEvents(_, id, count uintptr, paths **byte, flags *uint32, _ uintptr) {
	v, _ := streams.Load(id)
	n, ok := v.(*streamNotifier)
	if !ok {
		return // the stream closed before this callback ran
	}
	mask := unsafe.Slice(flags, count)
	for i, path := range unsafe.Slice(paths, count) {
		select {
		case n.incoming <- streamEvent{unix.BytePtrToString(path), mask[i]}:
		case <-n.done:
			return
		}
	}
}

func (a *streamAPI) subscribe(n *streamNotifier) (func(), error) {
	strs := make([]uintptr, 0, len(n.roots))
	defer func() {
		for _, s := range strs {
			a.release(s)
		}
	}()
	for path := range n.roots {
		const utf8 = 0x08000100
		s := a.newString(0, path, utf8)
		if s == 0 {
			return nil, fmt.Errorf("FSEvents: cannot encode %q", path)
		}
		strs = append(strs, s)
	}
	// Borrow the strings until FSEventStreamCreate copies the paths.
	array := a.newArray(0, &strs[0], len(strs), 0)
	if array == 0 {
		return nil, errors.New("FSEvents: cannot allocate paths")
	}
	defer a.release(array)
	queue := a.newQueue("watch.events", 0)
	if queue == 0 {
		return nil, errors.New("FSEvents: cannot create dispatch queue")
	}
	defer a.freeQueue(queue) // retained by the stream
	id := nextID.Add(1)
	const (
		sinceNow   = ^uint64(0)
		noDefer    = 0x02
		watchRoot  = 0x04
		fileEvents = 0x10
	)
	stream := a.create(0, a.callback, &[5]uintptr{0, id}, array, sinceNow, 0.025, noDefer|watchRoot|fileEvents)
	if stream == 0 {
		return nil, errors.New("FSEventStreamCreate failed")
	}
	streams.Store(id, n)
	a.setQueue(stream, queue)
	free := func() {
		streams.Delete(id)
		a.invalidate(stream)
		a.free(stream)
	}
	if !a.start(stream) {
		free()
		return nil, errors.New("FSEventStreamStart failed")
	}
	return func() {
		a.stop(stream)
		free()
	}, nil
}

type streamNotifier struct {
	roots    map[string][]string // canonical root to caller spellings
	ignore   func(string) bool
	known    map[string]struct{}
	incoming chan streamEvent
	events   chan fsnotify.Event
	errors   chan error
	done     <-chan struct{}
	cancel   context.CancelFunc
	stopped  chan struct{}
}

func newDefaultNotifier(ctx context.Context, roots []string, ignore func(string) bool) (*streamNotifier, error) {
	n := &streamNotifier{
		roots:    make(map[string][]string),
		ignore:   ignore,
		known:    make(map[string]struct{}),
		incoming: make(chan streamEvent, 256),
		events:   make(chan fsnotify.Event),
		errors:   make(chan error),
		stopped:  make(chan struct{}),
	}
	for _, root := range roots {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		path, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return nil, err
		}
		n.roots[path] = append(n.roots[path], filepath.Clean(root))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	n.cancel = cancel
	n.done = ctx.Done()
	stop := func() {}
	if len(n.roots) != 0 {
		a, err := loadAPI()
		if err != nil {
			cancel()
			return nil, err
		}
		stop, err = a.subscribe(n)
		if err != nil {
			cancel()
			return nil, err
		}
	}
	// Subscribe first so changes during the initial inventory are queued.
	for path, names := range n.roots {
		for _, name := range names {
			if err := n.scan(path, name, false); err != nil {
				cancel()
				stop()
				return nil, err
			}
		}
	}
	go n.run(stop)
	return n, nil
}

// FSEvents covers new subdirectories and forgets removed ones automatically.
func (*streamNotifier) Add(string) error                { return nil }
func (*streamNotifier) Remove(string) error             { return nil }
func (n *streamNotifier) Events() <-chan fsnotify.Event { return n.events }
func (n *streamNotifier) Errors() <-chan error          { return n.errors }

func (n *streamNotifier) Close() error {
	n.cancel()
	<-n.stopped
	return nil
}

func (n *streamNotifier) run(stop func()) {
	defer close(n.stopped)
	defer close(n.events)
	defer close(n.errors)
	defer stop()
	for {
		select {
		case <-n.done:
			return
		case event := <-n.incoming:
			n.handle(event)
		}
	}
}

func (n *streamNotifier) report(err error) {
	select {
	case n.errors <- err:
	case <-n.done:
	}
}

const (
	mustScan      = 0x01
	userDropped   = 0x02
	kernelDropped = 0x04
	idsWrapped    = 0x08
	rootChanged   = 0x20
	mountChanged  = 0xc0
	itemCreated   = 0x100
	itemRemoved   = 0x200
	itemRenamed   = 0x800
	itemModified  = 0x1000
	itemIsDir     = 0x20000
	itemCloned    = 0x400000
)

func (n *streamNotifier) handle(event streamEvent) {
	flags := event.flags
	if flags&(mustScan|userDropped|kernelDropped|idsWrapped|rootChanged|mountChanged) != 0 {
		n.report(fmt.Errorf("FSEvents flags %#x at %q, rescanning roots: %w", flags, event.path, fsnotify.ErrEventOverflow))
		for path, names := range n.roots {
			for _, name := range names {
				if err := n.scan(path, name, true); err != nil {
					n.report(err)
				}
			}
		}
		return
	}
	if flags&(itemCreated|itemRemoved|itemRenamed|itemModified|itemCloned) == 0 {
		return // metadata only
	}
	for root, names := range n.roots {
		rel, err := filepath.Rel(root, event.path)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		for _, name := range names {
			n.change(name, filepath.Join(name, rel), event)
		}
	}
}

func (n *streamNotifier) change(root, path string, event streamEvent) {
	flags := event.flags
	for p := path; ; p = filepath.Dir(p) {
		if n.ignore(p) {
			return
		}
		if p == root {
			break
		}
	}
	if flags&itemIsDir != 0 && flags&(itemCreated|itemRemoved|itemRenamed) != 0 {
		// Moving a populated directory may produce only one event.
		if err := n.scan(event.path, path, true); err != nil {
			n.report(err)
		}
		return
	}
	// Both ends of a rename share one flag, and flags may coalesce.
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		delete(n.known, path)
	} else {
		n.known[path] = struct{}{}
	}
	n.emit(path)
}

func (n *streamNotifier) emit(path string) {
	select {
	case n.events <- fsnotify.Event{Name: path, Op: fsnotify.Write}:
	case <-n.done:
	}
}

// Reconcile both sides of a lost interval. Even unchanged sizes and mtimes
// cannot rule out a write, so invalidate every surviving path as well.
func (n *streamNotifier) scan(source, root string, notify bool) error {
	missing := make(map[string]struct{})
	if _, exists := n.known[root]; notify && exists {
		prefix := strings.TrimSuffix(root, "/") + "/"
		for path := range n.known {
			if path == root || root == "." && filepath.IsLocal(path) || strings.HasPrefix(path, prefix) {
				missing[path] = struct{}{}
			}
		}
	}
	source = filepath.Clean(source)
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		select {
		case <-n.done:
			return context.Canceled
		default:
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if source != root {
			path = filepath.Join(root, strings.TrimPrefix(path, source))
		}
		if n.ignore(path) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		delete(missing, path)
		n.known[path] = struct{}{}
		if notify {
			n.emit(path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for path := range missing {
		delete(n.known, path)
		n.emit(path)
	}
	return nil
}

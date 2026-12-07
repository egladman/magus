//go:build (amd64 || arm64) && !buzz_safe && !buzz_unsafe

package vm

import (
	"bytes"
	"weak"

	"github.com/twitchyliquid64/golang-asm/obj"
)

// jitListen, when set, receives each chunk's instruction list and bytes as a
// backend assembles it. JITListing sets it under jitCompileMu.
var jitListen func(root *obj.Prog, label []*obj.Prog, buf []byte)

// JITListing assembles chunk again and returns its machine code, joined to the
// bytecode instruction each part implements. ok is false when no backend
// compiles the chunk. The new mapping is never entered and is released.
func JITListing(chunk *Chunk) (code JITCode, ok bool) {
	jitCompileMu.Lock()
	defer jitCompileMu.Unlock()
	jitListen = func(root *obj.Prog, label []*obj.Prog, buf []byte) {
		code = listJIT(root, label, buf)
	}
	defer func() { jitListen = nil }()
	jc, _ := safeCompileJIT(chunk)
	if jc == nil {
		return JITCode{}, false
	}
	defer unmapExecutable(jc.code)
	if cached, found := jitCacheLoad(weak.Make(chunk)); found && cached != nil {
		code.Cached = bytes.Equal(cached.code, jc.code)
	}
	return code, true
}

// listJIT walks the assembled instruction list. A label marks where an ip's
// code starts; what follows the last ip's return is cold.
func listJIT(root *obj.Prog, label []*obj.Prog, buf []byte) JITCode {
	ipOf := make(map[*obj.Prog]int, len(label))
	for ip, l := range label {
		ipOf[l] = ip
	}
	code := JITCode{Size: len(buf), Instrs: []JITInstr{}}
	ip, last := -1, len(label)-1
	for p := root; p != nil; p = p.Link {
		if at, isLabel := ipOf[p]; isLabel {
			ip = at
		}
		end := len(buf)
		if p.Link != nil {
			end = min(int(p.Link.Pc), len(buf))
		}
		pc := int(p.Pc)
		if end <= pc {
			continue
		}
		code.Instrs = append(code.Instrs, JITInstr{
			PC:    pc,
			IP:    ip,
			Bytes: bytes.Clone(buf[pc:end]),
			Asm:   p.InstructionString(),
		})
		if ip == last && p.As == obj.ARET {
			ip = -1
		}
	}
	return code
}

// enterNative runs compiled code, telling the tracer when one is set.
func (vm *VM) enterNative(chunk *Chunk, jc *compiledJIT, ctx *jitCtx) {
	if vm.tracer == nil {
		jitEntry(jc.entry, ctx)
		return
	}
	vm.tracer.NativeEnter(vm, chunk)
	jitEntry(jc.entry, ctx)
	exit, ip := NativeDone, -1
	switch ctx.status {
	case jitDeopt:
		exit, ip = NativeDeopt, int(ctx.resumeIP)
	case jitCancelCheck:
		exit, ip = NativePoll, int(ctx.resumeIP)
	}
	vm.tracer.NativeExit(vm, chunk, exit, ip)
}

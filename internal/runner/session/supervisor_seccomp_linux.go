//go:build linux

package session

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Offsets in struct seccomp_data from linux/seccomp.h.
const (
	seccompDataNr   = 0
	seccompDataArch = 4
	seccompDataArgs = 16

	// Each syscall argument is 64 bits. Checking both 32-bit halves keeps the
	// filter independent of the host's byte order.
	seccompArgSize  = 8
	seccompWordSize = 4
)

// A rule blocks a prlimit64 syscall number under one seccomp architecture.
type limitRule struct {
	arch uint32
	nrs  []uint32
}

// limitRules returns the prlimit64 numbers of the native architecture and, where
// the kernel runs 32-bit programs of the same architecture family, theirs too.
func limitRules() ([]limitRule, error) {
	switch runtime.GOARCH {
	case "amd64":
		// x32 has its own syscall bit; i386 has its own table.
		return []limitRule{
			{unix.AUDIT_ARCH_X86_64, []uint32{302, 0x40000000 | 302}},
			{unix.AUDIT_ARCH_I386, []uint32{340}},
		}, nil
	case "arm64":
		return []limitRule{
			{unix.AUDIT_ARCH_AARCH64, []uint32{261}},
			{unix.AUDIT_ARCH_ARM, []uint32{369}},
		}, nil
	case "386":
		return []limitRule{{unix.AUDIT_ARCH_I386, []uint32{340}}}, nil
	case "arm":
		return []limitRule{{unix.AUDIT_ARCH_ARM, []uint32{369}}}, nil
	case "riscv64":
		return []limitRule{{unix.AUDIT_ARCH_RISCV64, []uint32{261}}}, nil
	case "loong64":
		return []limitRule{{unix.AUDIT_ARCH_LOONGARCH64, []uint32{261}}}, nil
	case "ppc64":
		return []limitRule{
			{unix.AUDIT_ARCH_PPC64, []uint32{325}},
			{unix.AUDIT_ARCH_PPC, []uint32{325}},
		}, nil
	case "ppc64le":
		return []limitRule{
			{unix.AUDIT_ARCH_PPC64LE, []uint32{325}},
			{unix.AUDIT_ARCH_PPC, []uint32{325}},
		}, nil
	case "s390x":
		return []limitRule{{unix.AUDIT_ARCH_S390X, []uint32{334}}}, nil
	case "mips":
		return []limitRule{{unix.AUDIT_ARCH_MIPS, []uint32{4338}}}, nil
	case "mipsle":
		return []limitRule{{unix.AUDIT_ARCH_MIPSEL, []uint32{4338}}}, nil
	case "mips64":
		return []limitRule{{unix.AUDIT_ARCH_MIPS64, []uint32{5297}}}, nil
	case "mips64le":
		return []limitRule{{unix.AUDIT_ARCH_MIPSEL64, []uint32{5297}}}, nil
	default:
		return nil, fmt.Errorf("no process-limit filter for architecture %s", runtime.GOARCH)
	}
}

type bpfFix struct {
	at     int
	jt, jf string // empty means fall through to the next instruction
}

type bpfProgram struct {
	ins    []unix.SockFilter
	labels map[string]int
	fixes  []bpfFix
}

func (p *bpfProgram) emit(code uint16, k uint32) int {
	p.ins = append(p.ins, unix.SockFilter{Code: code, K: k})
	return len(p.ins) - 1
}

func (p *bpfProgram) label(name string) { p.labels[name] = len(p.ins) }

func (p *bpfProgram) branch(code uint16, k uint32, jt, jf string) {
	at := p.emit(code, k)
	p.fixes = append(p.fixes, bpfFix{at: at, jt: jt, jf: jf})
}

// limitFilter builds a classic BPF program that refuses prlimit64 when it would
// change another process's limits: pid is not 0 and the new-limit pointer is not
// NULL. Reads of another process's limits and calls for the caller itself pass.
func limitFilter(rules []limitRule) ([]unix.SockFilter, error) {
	p := bpfProgram{labels: map[string]int{}}
	load := uint16(unix.BPF_LD | unix.BPF_W | unix.BPF_ABS)
	jeq := uint16(unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K)
	ret := uint16(unix.BPF_RET | unix.BPF_K)

	p.emit(load, seccompDataArch)
	for i, rule := range rules {
		p.branch(jeq, rule.arch, fmt.Sprintf("arch%d", i), "")
	}
	p.emit(ret, unix.SECCOMP_RET_ALLOW)
	for i, rule := range rules {
		p.label(fmt.Sprintf("arch%d", i))
		p.emit(load, seccompDataNr)
		for j, nr := range rule.nrs {
			jf := ""
			if j == len(rule.nrs)-1 {
				jf = "allow"
			}
			p.branch(jeq, nr, "check", jf)
		}
	}

	p.label("check")
	p.emit(load, seccompDataArgs) // pid, low word
	p.branch(jeq, 0, "pidLowZero", "checkNew")
	p.label("pidLowZero")
	p.emit(load, seccompDataArgs+seccompWordSize) // pid, high word
	p.branch(jeq, 0, "allow", "checkNew")
	p.label("checkNew")
	p.emit(load, seccompDataArgs+2*seccompArgSize) // new limit, low word
	p.branch(jeq, 0, "ptrLowZero", "deny")
	p.label("ptrLowZero")
	p.emit(load, seccompDataArgs+2*seccompArgSize+seccompWordSize)
	p.branch(jeq, 0, "allow", "deny")
	p.label("allow")
	p.emit(ret, unix.SECCOMP_RET_ALLOW)
	p.label("deny")
	p.emit(ret, unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM))

	for _, fix := range p.fixes {
		offset := func(label string) (uint8, error) {
			if label == "" {
				return 0, nil
			}
			target, ok := p.labels[label]
			if !ok {
				return 0, fmt.Errorf("unknown BPF label %q", label)
			}
			delta := target - (fix.at + 1)
			if delta < 0 || delta > 255 {
				return 0, fmt.Errorf("BPF jump to %q is out of range", label)
			}
			return uint8(delta), nil
		}
		var err error
		if p.ins[fix.at].Jt, err = offset(fix.jt); err != nil {
			return nil, err
		}
		if p.ins[fix.at].Jf, err = offset(fix.jf); err != nil {
			return nil, err
		}
	}
	return p.ins, nil
}

// limitLockMemory holds the seccomp filter program and its descriptor in
// package storage. The kernel reads them while the syscall runs, and a growing
// goroutine stack can move local variables, so neither may live on the stack.
var limitLockMemory struct {
	program []unix.SockFilter
	filter  unix.SockFprog
}

// lockProcessLimits installs a seccomp filter in this process before it starts
// the sidecar. The filter is inherited by the sidecar and every command, so no
// same-user process can lower another session process's core limit. Linux lets
// a process of the same user change another one's RLIMIT_CORE with prlimit(2);
// a limit of 0 would let a dump reach a pipe collector where a limit of 1 stops
// it. Changing its own limit stays possible.
func lockProcessLimits() error {
	return lockProcessLimitsAround(nil)
}

// lockProcessLimitsAround is lockProcessLimits with a hook between preparing
// the syscall arguments and the syscall itself. Tests use the hook to force
// stack growth while the kernel's pointers are live.
func lockProcessLimitsAround(beforeInstall func()) error {
	rules, err := limitRules()
	if err != nil {
		return err
	}
	program, err := limitFilter(rules)
	if err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("set no_new_privs: %w", err)
	}
	limitLockMemory.program = program
	limitLockMemory.filter = unix.SockFprog{Len: uint16(len(program)), Filter: &limitLockMemory.program[0]}
	filter := uintptr(unsafe.Pointer(&limitLockMemory.filter))
	if beforeInstall != nil {
		beforeInstall()
	}
	err = unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, filter, 0, 0)
	runtime.KeepAlive(&limitLockMemory)
	if err != nil {
		return fmt.Errorf("install seccomp filter: %w", err)
	}
	return nil
}

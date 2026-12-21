//go:build wasip1

// Package main is the WASM guest entrypoint. abi.go is the iSDK boilerplate —
// it implements the host-required ABI (allocate/deallocate/Call) and dispatches
// op-strings to the domain handlers in handlers.go. DO NOT EDIT for normal modules.
package main

// #include <stdlib.h>
import "C"

import (
	"unsafe"
)

// main is empty: a WASM guest is driven only through its exported functions.
func main() {}

// allocate reserves size bytes of guest memory with malloc and returns the pointer; the host
// uses it to pass arguments in and the guest to hand results back.
//
//export allocate
func allocate(size uint32) uintptr {
	return uintptr(C.malloc(C.size_t(size)))
}

// deallocate frees memory obtained from allocate; size is part of the host ABI and unused.
//
//export deallocate
func deallocate(ptr uintptr, size uint32) {
	C.free(unsafe.Pointer(ptr))
}

// Call is the single host-facing entry point: it reads the op name and the auth and data
// buffers from guest memory, dispatches the op to its handler and returns the packed result
// (size << 32 | pointer) of a data or error envelope. An unknown op is an input error; a
// handler's GuestError keeps its code, any other error is a runtime error.
//
//export Call
func Call(opPtr, opLen, authPtr, authLen, dataPtr, dataLen uint32) uint64 {
	op := readString(opPtr, opLen)
	auth := readBytes(authPtr, authLen)
	data := readBytes(dataPtr, dataLen)

	var out []byte
	var derr error
	switch op { // cic:provider ABI dispatch (docs/design/specs/provider-abi.md)
	case "describe":
		out, derr = Describe(auth, data)
	case "validate":
		out, derr = Validate(auth, data)
	case "observe":
		out, derr = Observe(auth, data)
	case "plan":
		out, derr = Plan(auth, data)
	case "execute":
		out, derr = Execute(auth, data)
	case "poll":
		out, derr = Poll(auth, data)
	case "invoke":
		out, derr = Invoke(auth, data)
	case "destroy":
		out, derr = Destroy(auth, data)
	case opCreateVcn:
		out, derr = ProposeCreateVcn(auth, data)
	case opDeleteVcn:
		out, derr = ProposeDeleteVcn(auth, data)
	case opUpdateVcn:
		out, derr = ProposeUpdateVcn(auth, data)
	case opCreateSubnet:
		out, derr = ProposeCreateSubnet(auth, data)
	case opUpdateSubnet:
		out, derr = ProposeUpdateSubnet(auth, data)
	case opDeleteSubnet:
		out, derr = ProposeDeleteSubnet(auth, data)
	case opCreateInstance:
		out, derr = ProposeCreateInstance(auth, data)
	case opUpdateInstance:
		out, derr = ProposeUpdateInstance(auth, data)
	case opDeleteInstance:
		out, derr = ProposeDeleteInstance(auth, data)
	default:
		return pack(marshalErr(CodeInput, "unknown op: "+op))
	}
	if derr != nil {
		if ge, ok := derr.(*GuestError); ok {
			return pack(marshalErr(ge.Code, ge.Message))
		}
		return pack(marshalErr(CodeRuntime, derr.Error()))
	}
	return pack(marshalData(out))
}

// pack mirrors the host contract: (size << 32) | pointer (cicwasm.go:325).
func pack(b []byte) uint64 {
	if len(b) == 0 {
		return 0 // host treats packed 0 as null/empty (cicwasm.go:337-339)
	}
	ptr := allocate(uint32(len(b)))
	copy(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), len(b)), b)
	return (uint64(uint32(len(b))) << 32) | uint64(ptr)
}

// readString reads a host-written UTF-8 string from guest memory at ptr/len.
func readString(ptr, length uint32) string {
	return string(readBytes(ptr, length))
}

// readBytes reads a host-written byte slice from guest memory at ptr/len.
// The host writes via Memory().Write before calling Call (cicwasm.go:371-383)
// and deallocates the region afterwards — the guest must not retain the slice.
func readBytes(ptr, length uint32) []byte {
	if length == 0 {
		return nil
	}
	src := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), length)
	out := make([]byte, length)
	copy(out, src)
	return out
}

//go:build windows && amd64

package main

import (
	"testing"
	"unsafe"
)

func TestWindowsWFPStructABIsAndConstants(t *testing.T) {
	// Verify FWP_DATA_TYPE constants match Windows SDK fwptypes.h
	if fwpByteBlobType != 12 {
		t.Fatalf("fwpByteBlobType want 12 (FWP_BYTE_BLOB_TYPE), got %d", fwpByteBlobType)
	}
	if fwpV4AddrMaskType != 0x100 {
		t.Fatalf("fwpV4AddrMaskType want 0x100 (FWP_V4_ADDR_MASK), got 0x%x", fwpV4AddrMaskType)
	}
	if fwpV6AddrMaskType != 0x101 {
		t.Fatalf("fwpV6AddrMaskType want 0x101 (FWP_V6_ADDR_MASK), got 0x%x", fwpV6AddrMaskType)
	}

	// Verify exact amd64 struct sizes & key field offsets against Windows SDK fwpmtypes.h
	if got := unsafe.Sizeof(wfpGUID{}); got != 16 {
		t.Fatalf("sizeof(wfpGUID) want 16, got %d", got)
	}
	if got := unsafe.Sizeof(fwpByteBlob{}); got != 16 {
		t.Fatalf("sizeof(fwpByteBlob) want 16, got %d", got)
	}
	if got := unsafe.Sizeof(fwpmSession0{}); got != 72 {
		t.Fatalf("sizeof(fwpmSession0) want 72, got %d", got)
	}
	if got := unsafe.Sizeof(fwpmSubLayer0{}); got != 72 {
		t.Fatalf("sizeof(fwpmSubLayer0) want 72, got %d", got)
	}
	if got := unsafe.Sizeof(fwpValue0{}); got != 16 {
		t.Fatalf("sizeof(fwpValue0) want 16, got %d", got)
	}
	if got := unsafe.Sizeof(fwpmFilterCondition0{}); got != 40 {
		t.Fatalf("sizeof(fwpmFilterCondition0) want 40, got %d", got)
	}
	if got := unsafe.Sizeof(fwpmAction0{}); got != 20 {
		t.Fatalf("sizeof(fwpmAction0) want 20, got %d", got)
	}

	var f fwpmFilter0
	if got := unsafe.Sizeof(f); got != 200 {
		t.Fatalf("sizeof(fwpmFilter0) want 200, got %d", got)
	}
	if off := unsafe.Offsetof(f.LayerKey); off != 64 {
		t.Fatalf("offsetof(fwpmFilter0.LayerKey) want 64, got %d", off)
	}
	if off := unsafe.Offsetof(f.SubLayerKey); off != 80 {
		t.Fatalf("offsetof(fwpmFilter0.SubLayerKey) want 80, got %d", off)
	}
	if off := unsafe.Offsetof(f.Weight); off != 96 {
		t.Fatalf("offsetof(fwpmFilter0.Weight) want 96, got %d", off)
	}
	if off := unsafe.Offsetof(f.FilterCondition); off != 120 {
		t.Fatalf("offsetof(fwpmFilter0.FilterCondition) want 120, got %d", off)
	}
	if off := unsafe.Offsetof(f.Action); off != 128 {
		t.Fatalf("offsetof(fwpmFilter0.Action) want 128, got %d", off)
	}
	if off := unsafe.Offsetof(f.RawContext); off != 152 {
		t.Fatalf("offsetof(fwpmFilter0.RawContext) want 152, got %d", off)
	}
	if off := unsafe.Offsetof(f.Reserved); off != 168 {
		t.Fatalf("offsetof(fwpmFilter0.Reserved) want 168, got %d", off)
	}
	if off := unsafe.Offsetof(f.FilterId); off != 176 {
		t.Fatalf("offsetof(fwpmFilter0.FilterId) want 176, got %d", off)
	}
	if off := unsafe.Offsetof(f.EffectiveWeight); off != 184 {
		t.Fatalf("offsetof(fwpmFilter0.EffectiveWeight) want 184, got %d", off)
	}

	if got := unsafe.Sizeof(fwpV4AddrAndMask{}); got != 8 {
		t.Fatalf("sizeof(fwpV4AddrAndMask) want 8, got %d", got)
	}
	if got := unsafe.Sizeof(fwpV6AddrAndMask{}); got != 20 {
		t.Fatalf("sizeof(fwpV6AddrAndMask) want 20, got %d", got)
	}
}

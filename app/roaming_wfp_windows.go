//go:build windows

package main

import (
	"encoding/binary"
	"fmt"
	"net"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	modFwpuclnt                  = syscall.NewLazyDLL("fwpuclnt.dll")
	procFwpmEngineOpen0          = modFwpuclnt.NewProc("FwpmEngineOpen0")
	procFwpmEngineClose0         = modFwpuclnt.NewProc("FwpmEngineClose0")
	procFwpmTransactionBegin0    = modFwpuclnt.NewProc("FwpmTransactionBegin0")
	procFwpmTransactionCommit0   = modFwpuclnt.NewProc("FwpmTransactionCommit0")
	procFwpmTransactionAbort0    = modFwpuclnt.NewProc("FwpmTransactionAbort0")
	procFwpmSubLayerAdd0         = modFwpuclnt.NewProc("FwpmSubLayerAdd0")
	procFwpmSubLayerGetByKey0    = modFwpuclnt.NewProc("FwpmSubLayerGetByKey0")
	procFwpmSubLayerDeleteByKey0 = modFwpuclnt.NewProc("FwpmSubLayerDeleteByKey0")
	procFwpmFilterAdd0              = modFwpuclnt.NewProc("FwpmFilterAdd0")
	procFwpmFilterDeleteById0       = modFwpuclnt.NewProc("FwpmFilterDeleteById0")
	procFwpmFilterCreateEnumHandle0 = modFwpuclnt.NewProc("FwpmFilterCreateEnumHandle0")
	procFwpmFilterEnum0             = modFwpuclnt.NewProc("FwpmFilterEnum0")
	procFwpmFilterDestroyEnumHandle0 = modFwpuclnt.NewProc("FwpmFilterDestroyEnumHandle0")
	procFwpmGetAppIdFromFileName    = modFwpuclnt.NewProc("FwpmGetAppIdFromFileName0")
	procFwpmFreeMemory0             = modFwpuclnt.NewProc("FwpmFreeMemory0")
	procConvertInterfaceAliasToLuid = modIphlpapi.NewProc("ConvertInterfaceAliasToLuid")
	procConvertInterfaceNameToLuidW = modIphlpapi.NewProc("ConvertInterfaceNameToLuidW")
)

const (
	rpcCAuthnWinNT           = 10
	fwpmSessionFlagDynamic   = 0x00000001
	fwpErrAlreadyExists      = 0x80320009
	fwpErrSubLayerNotFound   = 0x80320007
	fwpErrFilterNotFound     = 0x80320003
	fwpErrInUse              = 0x8032000A
	fwpMatchEqual            = 0
	fwpActionBlockVal        = 0x00001001
	fwpActionPermitVal       = 0x00001002
	fwpUint8Type             = 1
	fwpUint64Type            = 4
	fwpByteBlobType          = 12    // FWP_BYTE_BLOB_TYPE
	fwpV4AddrMaskType        = 0x100 // FWP_V4_ADDR_MASK
	fwpV6AddrMaskType        = 0x101 // FWP_V6_ADDR_MASK
)

type wfpGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// Fixed Cairn Roaming WFP SubLayer GUID: {C41A9E14-7B2C-4F55-9A01-CA1A00010014}
var cairnWFPSubLayerGUID = wfpGUID{
	Data1: 0xC41A9E14,
	Data2: 0x7B2C,
	Data3: 0x4F55,
	Data4: [8]byte{0x9A, 0x01, 0xCA, 0x1A, 0x00, 0x01, 0x00, 0x14},
}

// Standard Windows WFP Layer & Condition GUIDs (from fwpmu.h)
var (
	// FWPM_LAYER_ALE_AUTH_CONNECT_V4: {c38d57d1-05a7-4c33-904f-7fbceee60e82}
	fwpmLayerALEAuthConnectV4 = wfpGUID{
		Data1: 0xc38d57d1, Data2: 0x05a7, Data3: 0x4c33,
		Data4: [8]byte{0x90, 0x4f, 0x7f, 0xbc, 0xee, 0xe6, 0x0e, 0x82},
	}
	// FWPM_LAYER_ALE_AUTH_CONNECT_V6: {4a72393b-319f-44bc-84c3-ba54dcb3b6b4}
	fwpmLayerALEAuthConnectV6 = wfpGUID{
		Data1: 0x4a72393b, Data2: 0x319f, Data3: 0x44bc,
		Data4: [8]byte{0x84, 0xc3, 0xba, 0x54, 0xdc, 0xb3, 0xb6, 0xb4},
	}
	// FWPM_CONDITION_ALE_APP_ID: {d78e1e87-8644-4ea5-9437-d809ecefc971}
	fwpmConditionALEAppID = wfpGUID{
		Data1: 0xd78e1e87, Data2: 0x8644, Data3: 0x4ea5,
		Data4: [8]byte{0x94, 0x37, 0xd8, 0x09, 0xec, 0xef, 0xc9, 0x71},
	}
	// FWPM_CONDITION_IP_REMOTE_ADDRESS: {b235ae9a-1d64-49b8-a44c-5ff3d9095045}
	fwpmConditionIPRemoteAddress = wfpGUID{
		Data1: 0xb235ae9a, Data2: 0x1d64, Data3: 0x49b8,
		Data4: [8]byte{0xa4, 0x4c, 0x5f, 0xf3, 0xd9, 0x09, 0x50, 0x45},
	}
	// FWPM_CONDITION_IP_LOCAL_INTERFACE: {4cd62a49-59c3-4969-b7f3-bda5d32890a4}
	fwpmConditionIPLocalInterface = wfpGUID{
		Data1: 0x4cd62a49, Data2: 0x59c3, Data3: 0x4969,
		Data4: [8]byte{0xb7, 0xf3, 0xbd, 0xa5, 0xd3, 0x28, 0x90, 0xa4},
	}
)

type fwpByteBlob struct {
	Size uint32
	_    uint32
	Data uintptr
}

type fwpmDisplayData0 struct {
	Name        *uint16
	Description *uint16
}

type fwpmSession0 struct {
	SessionKey           wfpGUID
	DisplayData          fwpmDisplayData0
	Flags                uint32
	TxnWaitTimeoutInMSec uint32
	ProcessId            uint32
	_                    uint32
	Sid                  uintptr
	Username             *uint16
	KernelMode           uint32
	_                    uint32
}

type fwpmSubLayer0 struct {
	SubLayerKey  wfpGUID
	DisplayData  fwpmDisplayData0
	Flags        uint32
	_            uint32
	ProviderKey  *wfpGUID
	ProviderData fwpByteBlob
	Weight       uint16
	_            [6]byte
}

type fwpValue0 struct {
	Type  uint32
	_     uint32
	Value uint64
}

type fwpmFilterCondition0 struct {
	FieldKey       wfpGUID
	MatchType      uint32
	_              uint32
	ConditionValue fwpValue0
}

type fwpmAction0 struct {
	Type       uint32
	FilterType wfpGUID
}

type fwpmFilter0 struct {
	FilterKey           wfpGUID
	DisplayData         fwpmDisplayData0
	Flags               uint32
	_                   uint32
	ProviderKey         *wfpGUID
	ProviderData        fwpByteBlob
	LayerKey            wfpGUID
	SubLayerKey         wfpGUID
	Weight              fwpValue0
	NumFilterConditions uint32
	_                   uint32
	FilterCondition     *fwpmFilterCondition0
	Action              fwpmAction0
	_                   uint32
	RawContext          uint64
	_                   uint64 // union { UINT64 rawContext; GUID providerContextKey; } is 16 bytes
	Reserved            *wfpGUID
	FilterId            uint64
	EffectiveWeight     fwpValue0
}

type fwpV4AddrAndMask struct {
	Addr uint32
	Mask uint32
}

type fwpV6AddrAndMask struct {
	Addr         [16]byte
	PrefixLength uint8
	_            [3]byte
}

// WinWFPBackend implements WFPBackend using Windows Filtering Platform (fwpuclnt.dll)
// with FWPM_SESSION_FLAG_DYNAMIC so Windows kernel automatically destroys all filters on crash/exit.
type WinWFPBackend struct {
	mu             sync.Mutex
	engineHandle   uintptr
	subLayerAdded  bool
	activeFilterID []uint64
}

func newPlatformWFPBackend() WFPBackend {
	return &WinWFPBackend{}
}

func (b *WinWFPBackend) Name() string {
	return "windows_wfp_dynamic"
}

func (b *WinWFPBackend) IsDynamicSession() bool {
	return true
}

func (b *WinWFPBackend) ensureSessionLocked() error {
	if b.engineHandle != 0 {
		return nil
	}
	namePtr, _ := syscall.UTF16PtrFromString("CairnRoamingGuard")
	descPtr, _ := syscall.UTF16PtrFromString("Cairn AI Roaming 0ms Anti-Race Dynamic Session")
	sess := fwpmSession0{
		DisplayData: fwpmDisplayData0{
			Name:        namePtr,
			Description: descPtr,
		},
		Flags: fwpmSessionFlagDynamic,
	}
	var handle uintptr
	r0, _, _ := procFwpmEngineOpen0.Call(
		0,
		uintptr(rpcCAuthnWinNT),
		0,
		uintptr(unsafe.Pointer(&sess)),
		uintptr(unsafe.Pointer(&handle)),
	)
	runtime.KeepAlive(namePtr)
	runtime.KeepAlive(descPtr)
	runtime.KeepAlive(&sess)
	if r0 != 0 || handle == 0 {
		return fmt.Errorf("FwpmEngineOpen0 失败 (0x%08x)", uint32(r0))
	}
	b.engineHandle = handle
	b.subLayerAdded = false
	return nil
}

func (b *WinWFPBackend) ensureSubLayerLocked() error {
	if b.subLayerAdded {
		return nil
	}
	namePtr, _ := syscall.UTF16PtrFromString("CairnRoamingGuardSubLayer")
	descPtr, _ := syscall.UTF16PtrFromString("Cairn AI Roaming Fail-Closed SubLayer")
	sl := fwpmSubLayer0{
		SubLayerKey: cairnWFPSubLayerGUID,
		DisplayData: fwpmDisplayData0{
			Name:        namePtr,
			Description: descPtr,
		},
		Weight: 0x7FFF,
	}
	r0, _, _ := procFwpmSubLayerAdd0.Call(b.engineHandle, uintptr(unsafe.Pointer(&sl)), 0)
	runtime.KeepAlive(namePtr)
	runtime.KeepAlive(descPtr)
	runtime.KeepAlive(&sl)
	if r0 != 0 && uint32(r0) != fwpErrAlreadyExists {
		return fmt.Errorf("FwpmSubLayerAdd0 失败 (0x%08x)", uint32(r0))
	}
	b.subLayerAdded = true
	return nil
}

func (b *WinWFPBackend) ApplyRules(rules []WFPRuleSpec, dryRun bool) (WFPApplyResult, error) {
	if dryRun {
		// Validate rule syntax without touching Windows kernel WFP state.
		for _, r := range rules {
			if r.CIDR != "" {
				if _, _, err := net.ParseCIDR(r.CIDR); err != nil {
					return WFPApplyResult{}, fmt.Errorf("无效 CIDR %q: %w", r.CIDR, err)
				}
			}
			if r.AppPath != "" {
				if _, err := SanitizeProtectedExePath(r.AppPath); err != nil {
					return WFPApplyResult{}, err
				}
			}
		}
		permCnt, blkCnt := countWFPRuleActions(rules)
		return WFPApplyResult{
			TotalApplied:  len(rules),
			PermitApplied: permCnt,
			BlockApplied:  blkCnt,
		}, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.ensureSessionLocked(); err != nil {
		return WFPApplyResult{}, err
	}

	rTxn, _, _ := procFwpmTransactionBegin0.Call(b.engineHandle, 0)
	if rTxn != 0 {
		return WFPApplyResult{}, fmt.Errorf("FwpmTransactionBegin0 失败 (0x%08x)", uint32(rTxn))
	}

	prevSubLayerAdded := b.subLayerAdded
	committed := false
	defer func() {
		if !committed && b.engineHandle != 0 {
			_, _, _ = procFwpmTransactionAbort0.Call(b.engineHandle)
			b.subLayerAdded = prevSubLayerAdded
		}
	}()

	if err := b.ensureSubLayerLocked(); err != nil {
		return WFPApplyResult{}, err
	}

	// Remove previous filters atomically inside the same transaction
	for _, fid := range b.activeFilterID {
		_, _, _ = procFwpmFilterDeleteById0.Call(b.engineHandle, uintptr(fid))
	}

	_, expectedBlockRules := countWFPRuleActions(rules)
	newIDs := make([]uint64, 0, len(rules))
	permitApplied := 0
	blockApplied := 0
	skippedSeen := make(map[string]struct{})
	var skippedApps []string

	for _, spec := range rules {
		fid, err := b.addSingleFilterLocked(spec)
		if err != nil {
			return WFPApplyResult{
				PermitApplied:   permitApplied,
				BlockApplied:    blockApplied,
				SkippedAppPaths: skippedApps,
			}, err
		}
		if fid != 0 {
			newIDs = append(newIDs, fid)
			if spec.Action == WFPActionPermit {
				permitApplied++
			} else if spec.Action == WFPActionBlock {
				blockApplied++
			}
		} else if spec.AppPath != "" {
			key := strings.ToLower(spec.AppPath)
			if _, dup := skippedSeen[key]; !dup {
				skippedSeen[key] = struct{}{}
				skippedApps = append(skippedApps, spec.AppPath)
			}
		}
	}

	// Abort transaction before committing if the policy required AI block filters but ZERO applied.
	if expectedBlockRules > 0 && blockApplied == 0 {
		detail := "无可用受保护 AI 可执行文件"
		if len(skippedApps) > 0 {
			detail = "无法解析 AppID 的路径: " + strings.Join(skippedApps, ", ")
		}
		return WFPApplyResult{
			TotalApplied:    0,
			PermitApplied:   permitApplied,
			BlockApplied:    0,
			SkippedAppPaths: skippedApps,
		}, fmt.Errorf("WFP 阻断规则生效数为 0（放行规则 %d 条，%s），已中止事务避免误报护航生效", permitApplied, detail)
	}

	rCommit, _, _ := procFwpmTransactionCommit0.Call(b.engineHandle)
	if rCommit != 0 {
		return WFPApplyResult{
			PermitApplied:   permitApplied,
			BlockApplied:    blockApplied,
			SkippedAppPaths: skippedApps,
		}, fmt.Errorf("FwpmTransactionCommit0 失败 (0x%08x)", uint32(rCommit))
	}
	committed = true
	b.activeFilterID = newIDs
	return WFPApplyResult{
		TotalApplied:    len(newIDs),
		PermitApplied:   permitApplied,
		BlockApplied:    blockApplied,
		SkippedAppPaths: skippedApps,
	}, nil
}

func (b *WinWFPBackend) addSingleFilterLocked(spec WFPRuleSpec) (uint64, error) {
	var layer wfpGUID
	switch spec.Layer {
	case WFPLayerALEConnectV4:
		layer = fwpmLayerALEAuthConnectV4
	case WFPLayerALEConnectV6:
		layer = fwpmLayerALEAuthConnectV6
	default:
		return 0, fmt.Errorf("不支持的 WFP 层: %s", spec.Layer)
	}

	var actionType uint32
	switch spec.Action {
	case WFPActionPermit:
		actionType = fwpActionPermitVal
	case WFPActionBlock:
		actionType = fwpActionBlockVal
	default:
		return 0, fmt.Errorf("不支持的 WFP 动作: %s", spec.Action)
	}

	var conds []fwpmFilterCondition0
	var appBlobPtr uintptr
	defer func() {
		if appBlobPtr != 0 {
			_, _, _ = procFwpmFreeMemory0.Call(uintptr(unsafe.Pointer(&appBlobPtr)))
		}
	}()

	// Keep allocated condition payloads alive until FwpmFilterAdd0 returns.
	var v4Mask fwpV4AddrAndMask
	var v6Mask fwpV6AddrAndMask
	var ifaceLUID uint64

	if spec.AppPath != "" {
		pathUTF16, err := syscall.UTF16PtrFromString(spec.AppPath)
		if err != nil {
			return 0, err
		}
		r0, _, _ := procFwpmGetAppIdFromFileName.Call(
			uintptr(unsafe.Pointer(pathUTF16)),
			uintptr(unsafe.Pointer(&appBlobPtr)),
		)
		runtime.KeepAlive(pathUTF16)
		if r0 != 0 || appBlobPtr == 0 {
			// If executable does not exist on this host yet, skip gracefully instead of failing entire batch.
			return 0, nil
		}
		conds = append(conds, fwpmFilterCondition0{
			FieldKey:  fwpmConditionALEAppID,
			MatchType: fwpMatchEqual,
			ConditionValue: fwpValue0{
				Type:  fwpByteBlobType,
				Value: uint64(appBlobPtr),
			},
		})
	}

	if spec.CIDR != "" {
		ip, ipNet, err := net.ParseCIDR(spec.CIDR)
		if err != nil {
			return 0, err
		}
		if spec.Layer == WFPLayerALEConnectV4 {
			ip4 := ip.To4()
			if ip4 == nil || len(ipNet.Mask) != 4 {
				return 0, fmt.Errorf("无效 IPv4 CIDR: %s", spec.CIDR)
			}
			v4Mask = fwpV4AddrAndMask{
				Addr: binary.BigEndian.Uint32(ip4),
				Mask: binary.BigEndian.Uint32(ipNet.Mask),
			}
			conds = append(conds, fwpmFilterCondition0{
				FieldKey:  fwpmConditionIPRemoteAddress,
				MatchType: fwpMatchEqual,
				ConditionValue: fwpValue0{
					Type:  fwpV4AddrMaskType,
					Value: uint64(uintptr(unsafe.Pointer(&v4Mask))),
				},
			})
		} else {
			ip16 := ip.To16()
			ones, _ := ipNet.Mask.Size()
			copy(v6Mask.Addr[:], ip16)
			v6Mask.PrefixLength = uint8(ones)
			conds = append(conds, fwpmFilterCondition0{
				FieldKey:  fwpmConditionIPRemoteAddress,
				MatchType: fwpMatchEqual,
				ConditionValue: fwpValue0{
					Type:  fwpV6AddrMaskType,
					Value: uint64(uintptr(unsafe.Pointer(&v6Mask))),
				},
			})
		}
	}

	if spec.InterfaceName != "" {
		luid, ok := lookupInterfaceLUID(spec.InterfaceName)
		if !ok {
			// Never silently skip the Wintun permit rule while still installing per-app block rules.
			return 0, fmt.Errorf("无法解析 Wintun 接口 %q 的 LUID，中止下发以避免误锁受保护 AI 客户端", spec.InterfaceName)
		}
		ifaceLUID = luid
		conds = append(conds, fwpmFilterCondition0{
			FieldKey:  fwpmConditionIPLocalInterface,
			MatchType: fwpMatchEqual,
			ConditionValue: fwpValue0{
				Type:  fwpUint64Type,
				Value: uint64(uintptr(unsafe.Pointer(&ifaceLUID))),
			},
		})
	}

	// Safety guard: never install a block filter with zero conditions (prevents global lockout).
	if actionType == fwpActionBlockVal && len(conds) == 0 {
		return 0, fmt.Errorf("安全拦截：拒绝下发无条件的全局 WFP 阻断规则 %q", spec.Name)
	}

	namePtr, _ := syscall.UTF16PtrFromString(spec.Name)
	descPtr, _ := syscall.UTF16PtrFromString(spec.Reason)
	filter := fwpmFilter0{
		DisplayData: fwpmDisplayData0{
			Name:        namePtr,
			Description: descPtr,
		},
		LayerKey:    layer,
		SubLayerKey: cairnWFPSubLayerGUID,
		Weight: fwpValue0{
			Type:  fwpUint8Type,
			Value: uint64(spec.Weight),
		},
		NumFilterConditions: uint32(len(conds)),
		Action: fwpmAction0{
			Type: actionType,
		},
	}
	if len(conds) > 0 {
		filter.FilterCondition = &conds[0]
	}

	var filterID uint64
	r0, _, _ := procFwpmFilterAdd0.Call(
		b.engineHandle,
		uintptr(unsafe.Pointer(&filter)),
		0,
		uintptr(unsafe.Pointer(&filterID)),
	)
	runtime.KeepAlive(&v4Mask)
	runtime.KeepAlive(&v6Mask)
	runtime.KeepAlive(&ifaceLUID)
	runtime.KeepAlive(conds)
	runtime.KeepAlive(namePtr)
	runtime.KeepAlive(descPtr)
	runtime.KeepAlive(&filter)
	if r0 != 0 {
		return 0, fmt.Errorf("FwpmFilterAdd0(%s) 失败 (0x%08x)", spec.Name, uint32(r0))
	}
	return filterID, nil
}

func (b *WinWFPBackend) ClearAll() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.engineHandle == 0 {
		b.activeFilterID = nil
		b.subLayerAdded = false
		return nil
	}

	rTxn, _, _ := procFwpmTransactionBegin0.Call(b.engineHandle, 0)
	if rTxn == 0 {
		for _, fid := range b.activeFilterID {
			_, _, _ = procFwpmFilterDeleteById0.Call(b.engineHandle, uintptr(fid))
		}
		_, _, _ = procFwpmSubLayerDeleteByKey0.Call(b.engineHandle, uintptr(unsafe.Pointer(&cairnWFPSubLayerGUID)))
		rCommit, _, _ := procFwpmTransactionCommit0.Call(b.engineHandle)
		if rCommit != 0 {
			_, _, _ = procFwpmTransactionAbort0.Call(b.engineHandle)
			return fmt.Errorf("FwpmTransactionCommit0(ClearAll) 失败 (0x%08x)", uint32(rCommit))
		}
	} else {
		for _, fid := range b.activeFilterID {
			_, _, _ = procFwpmFilterDeleteById0.Call(b.engineHandle, uintptr(fid))
		}
		_, _, _ = procFwpmSubLayerDeleteByKey0.Call(b.engineHandle, uintptr(unsafe.Pointer(&cairnWFPSubLayerGUID)))
	}
	b.activeFilterID = nil
	b.subLayerAdded = false
	return nil
}

// CleanupOrphans opens a short-lived WFP session and deletes any leftover Cairn sublayer
// (if not currently referenced by an active dynamic session).
func (b *WinWFPBackend) CleanupOrphans() error {
	return CleanupOrphanedWFPRules()
}

func (b *WinWFPBackend) HealthCheck() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.engineHandle == 0 && len(b.activeFilterID) > 0 {
		return fmt.Errorf("WFP 动态会话句柄丢失")
	}
	if b.engineHandle != 0 && len(b.activeFilterID) > 0 {
		var subLayerPtr uintptr
		r0, _, _ := procFwpmSubLayerGetByKey0.Call(
			b.engineHandle,
			uintptr(unsafe.Pointer(&cairnWFPSubLayerGUID)),
			uintptr(unsafe.Pointer(&subLayerPtr)),
		)
		if subLayerPtr != 0 {
			_, _, _ = procFwpmFreeMemory0.Call(uintptr(unsafe.Pointer(&subLayerPtr)))
		}
		if r0 != 0 {
			// BFE restarted or session invalidated: close stale handle so caller triggers atomic reapply.
			_, _, _ = procFwpmEngineClose0.Call(b.engineHandle)
			b.engineHandle = 0
			b.subLayerAdded = false
			b.activeFilterID = nil
			return fmt.Errorf("WFP 会话探活失败 (0x%08x)，需要重建动态会话", uint32(r0))
		}
	}
	return nil
}

func (b *WinWFPBackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.engineHandle != 0 {
		_, _, _ = procFwpmEngineClose0.Call(b.engineHandle)
		b.engineHandle = 0
	}
	b.activeFilterID = nil
	b.subLayerAdded = false
	return nil
}

type wfpOrphanFilterEntry struct {
	FilterID    uint64
	SubLayerKey wfpGUID
}

type wfpCleanupOps struct {
	deleteSubLayer func() uint32
	enumFilters    func() ([]wfpOrphanFilterEntry, error)
	deleteFilter   func(filterID uint64) uint32
}

// cleanupOrphanedWFPRulesWithOps deletes cairnWFPSubLayerGUID; if FWP_E_IN_USE is returned,
// it enumerates all filters referencing cairnWFPSubLayerGUID, deletes them, and retries deleting the SubLayer.
func cleanupOrphanedWFPRulesWithOps(ops wfpCleanupOps) error {
	code := ops.deleteSubLayer()
	if code == 0 || code == fwpErrSubLayerNotFound {
		return nil
	}
	if code != fwpErrInUse {
		return fmt.Errorf("清理 WFP 残留 SubLayer 失败 (0x%08x)", code)
	}

	entries, err := ops.enumFilters()
	if err != nil {
		return fmt.Errorf("枚举 WFP 残留过滤器失败: %w", err)
	}
	deleted := 0
	for _, ent := range entries {
		if ent.SubLayerKey != cairnWFPSubLayerGUID || ent.FilterID == 0 {
			continue
		}
		delCode := ops.deleteFilter(ent.FilterID)
		if delCode == 0 || delCode == fwpErrFilterNotFound {
			deleted++
		}
	}

	code2 := ops.deleteSubLayer()
	if code2 == 0 || code2 == fwpErrSubLayerNotFound {
		return nil
	}
	return fmt.Errorf("清理 WFP 残留 SubLayer 仍失败 (0x%08x，已删除 %d 条关联过滤器)", code2, deleted)
}

func enumAllWFPFilters(handle uintptr) ([]wfpOrphanFilterEntry, error) {
	var enumHandle uintptr
	r0, _, _ := procFwpmFilterCreateEnumHandle0.Call(handle, 0, uintptr(unsafe.Pointer(&enumHandle)))
	if r0 != 0 || enumHandle == 0 {
		return nil, fmt.Errorf("FwpmFilterCreateEnumHandle0 失败 (0x%08x)", uint32(r0))
	}
	defer procFwpmFilterDestroyEnumHandle0.Call(handle, enumHandle)

	const pageSize uint32 = 128
	const maxPages = 256
	var out []wfpOrphanFilterEntry
	for page := 0; page < maxPages; page++ {
		var entries **fwpmFilter0
		var numReturned uint32
		rEnum, _, _ := procFwpmFilterEnum0.Call(
			handle,
			enumHandle,
			uintptr(pageSize),
			uintptr(unsafe.Pointer(&entries)),
			uintptr(unsafe.Pointer(&numReturned)),
		)
		if rEnum != 0 {
			if entries != nil {
				_, _, _ = procFwpmFreeMemory0.Call(uintptr(unsafe.Pointer(&entries)))
			}
			return out, fmt.Errorf("FwpmFilterEnum0 失败 (0x%08x)", uint32(rEnum))
		}
		if numReturned == 0 || entries == nil {
			if entries != nil {
				_, _, _ = procFwpmFreeMemory0.Call(uintptr(unsafe.Pointer(&entries)))
			}
			break
		}
		filterSlice := unsafe.Slice(entries, numReturned)
		for _, f := range filterSlice {
			if f == nil {
				continue
			}
			out = append(out, wfpOrphanFilterEntry{
				FilterID:    f.FilterId,
				SubLayerKey: f.SubLayerKey,
			})
		}
		_, _, _ = procFwpmFreeMemory0.Call(uintptr(unsafe.Pointer(&entries)))
		if numReturned < pageSize {
			break
		}
	}
	return out, nil
}

// CleanupOrphanedWFPRules performs an idempotent best-effort cleanup of any leftover Cairn WFP SubLayer.
// When FWP_E_IN_USE occurs due to orphaned filters referencing cairnWFPSubLayerGUID, it enumerates and
// deletes those filters first before retrying SubLayer deletion.
// Safe to call during service startup, shutdown, and uninstall.
func CleanupOrphanedWFPRules() error {
	var handle uintptr
	r0, _, _ := procFwpmEngineOpen0.Call(0, uintptr(rpcCAuthnWinNT), 0, 0, uintptr(unsafe.Pointer(&handle)))
	if r0 != 0 || handle == 0 {
		// Non-elevated contexts cannot open BFE; return nil silently when not elevated.
		if !IsProcessElevated() {
			return nil
		}
		return fmt.Errorf("清理 WFP 残留时打开引擎失败 (0x%08x)", uint32(r0))
	}
	defer procFwpmEngineClose0.Call(handle)

	return cleanupOrphanedWFPRulesWithOps(wfpCleanupOps{
		deleteSubLayer: func() uint32 {
			rDel, _, _ := procFwpmSubLayerDeleteByKey0.Call(handle, uintptr(unsafe.Pointer(&cairnWFPSubLayerGUID)))
			return uint32(rDel)
		},
		enumFilters: func() ([]wfpOrphanFilterEntry, error) {
			return enumAllWFPFilters(handle)
		},
		deleteFilter: func(filterID uint64) uint32 {
			rDel, _, _ := procFwpmFilterDeleteById0.Call(handle, uintptr(filterID))
			return uint32(rDel)
		},
	})
}

func lookupInterfaceLUID(alias string) (uint64, bool) {
	trimmed := strings.TrimSpace(alias)
	if trimmed == "" {
		return 0, false
	}
	namePtr, err := syscall.UTF16PtrFromString(trimmed)
	if err != nil {
		return 0, false
	}
	var luid uint64
	// Prefer ConvertInterfaceAliasToLuid for friendly adapter names like "CairnGateway",
	// falling back to ConvertInterfaceNameToLuidW for NDIS device names.
	r0, _, _ := procConvertInterfaceAliasToLuid.Call(
		uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(&luid)),
	)
	runtime.KeepAlive(namePtr)
	if r0 == 0 && luid != 0 {
		return luid, true
	}
	luid = 0
	r1, _, _ := procConvertInterfaceNameToLuidW.Call(
		uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(&luid)),
	)
	runtime.KeepAlive(namePtr)
	if r1 != 0 || luid == 0 {
		return 0, false
	}
	return luid, true
}

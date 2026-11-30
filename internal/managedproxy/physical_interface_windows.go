package managedproxy

import (
	"context"
	"errors"
	"runtime"
	"time"
	"unsafe"

	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
	"golang.org/x/sys/windows"
)

const windowsHardwareInterface = 1 << 0 // MIB_IF_ROW2.InterfaceAndOperStatusFlags.HardwareInterface

// Only virtual adapters (a Windows VM, a cloud host) also end here. A new
// value each time: the workbench completes a failure for the job it ends.
func errNoWindowsInterface() error {
	return usererror.Because("原因是找不到可用的 IPv4 出口网卡", "连接以太网、Wi-Fi 或 PPPoE 宽带后重试", nil)
}

func windowsPhysicalInterface(ctx context.Context) (string, error) {
	// IP Helper calls are synchronous. Check the deadline between calls and
	// reject late results when a call returns.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	adapters, err := windowsPhysicalAdapters(ctx)
	if err != nil {
		return "", usererror.Because("原因是读不出 Windows 的网卡信息", "重试", err)
	}
	if err := ctx.Err(); err != nil {
		return "", usererror.Because("原因是查询 Windows 网卡超时（10 秒）", "重试", err)
	}
	if len(adapters) == 0 {
		return "", errNoWindowsInterface()
	}
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_INET, &table); err != nil {
		return "", usererror.Because("原因是读不出 Windows 的 IPv4 路由", "重试", err)
	}
	if table == nil {
		return "", errNoWindowsInterface()
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	if err := ctx.Err(); err != nil {
		return "", usererror.Because("原因是查询 Windows IPv4 路由超时（10 秒）", "重试", err)
	}
	name := selectWindowsPhysicalInterface(adapters, table.Rows())
	if name == "" {
		return "", errNoWindowsInterface()
	}
	return name, nil
}

func windowsPhysicalAdapters(ctx context.Context) (map[uint32]windowsPhysicalAdapter, error) {
	size := uint32(15000) // Recommended initial buffer for GetAdaptersAddresses.
	flags := uint32(windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST | windows.GAA_FLAG_SKIP_DNS_SERVER)
	var buffer []byte
	var first *windows.IpAdapterAddresses
	for attempts := 0; ; attempts++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		buffer = make([]byte, size)
		first = (*windows.IpAdapterAddresses)(unsafe.Pointer(&buffer[0]))
		// AF_UNSPEC also lists hardware adapters whose IPv4 binding moved to a
		// Hyper-V external switch; IPv4 eligibility is checked per adapter.
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, flags, 0, first, &size)
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) && size > uint32(len(buffer)) && attempts < 3 {
			continue
		}
		if errors.Is(err, windows.ERROR_NO_DATA) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		break
	}

	var list []windowsAdapterInfo
	var pppoeConnections map[string]bool
	for adapter := first; adapter != nil; adapter = adapter.Next {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if adapter.IfIndex == 0 || adapter.OperStatus != windows.IfOperStatusUp {
			continue
		}
		row := windows.MibIfRow2{InterfaceIndex: adapter.IfIndex}
		// WithoutStatistics avoids asking the driver for counters that we do not need.
		if err := windows.GetIfEntry2Ex(windows.MibIfEntryNormalWithoutStatistics, &row); err != nil ||
			row.OperStatus != windows.IfOperStatusUp {
			continue
		}
		info := windowsAdapterInfo{
			index:    adapter.IfIndex,
			metric:   adapter.Ipv4Metric,
			hardware: row.InterfaceAndOperStatusFlags&windowsHardwareInterface != 0,
			ipv4:     hasPreferredWindowsIPv4(adapter.FirstUnicastAddress),
		}
		if n := min(int(adapter.PhysicalAddressLength), len(adapter.PhysicalAddress)); n > 0 {
			info.mac = append([]byte(nil), adapter.PhysicalAddress[:n]...)
		}
		if adapter.FriendlyName != nil {
			info.name = windows.UTF16PtrToString(adapter.FriendlyName)
		}
		if adapter.Description != nil {
			info.description = windows.UTF16PtrToString(adapter.Description)
		}
		// VPNs use IF_TYPE_PPP too; RAS tells a PPPoE dial-up connection apart.
		if row.Type == windows.IF_TYPE_PPP && info.ipv4 {
			if pppoeConnections == nil {
				pppoeConnections = windowsPPPoEConnections(ctx)
			}
			info.pppoe = pppoeConnections[info.name]
		}
		list = append(list, info)
	}
	runtime.KeepAlive(buffer)
	return windowsUplinkAdapters(list), nil
}

func hasPreferredWindowsIPv4(first *windows.IpAdapterUnicastAddress) bool {
	for address := first; address != nil; address = address.Next {
		if address.DadState != windows.IpDadStatePreferred || address.Address.Sockaddr == nil {
			continue
		}
		ip := address.Address.IP()
		if ip.To4() != nil && !ip.IsLinkLocalUnicast() && !ip.IsLoopback() && !ip.IsUnspecified() {
			return true
		}
	}
	return false
}

func selectWindowsPhysicalInterface(adapters map[uint32]windowsPhysicalAdapter, routes []windows.MibIpForwardRow2) string {
	// windowsUplinkAdapters kept only what counts as physical on this machine
	// and carries IPv4.
	candidates := map[uint32]*uplink{}
	for index, adapter := range adapters {
		candidates[index] = &uplink{Name: adapter.name, Physical: true, IPv4: true, Order: index}
	}
	for _, route := range routes {
		c := candidates[route.InterfaceIndex]
		if c == nil || route.DestinationPrefix.Prefix.Family != windows.AF_INET || route.DestinationPrefix.PrefixLength != 0 ||
			route.NextHop.Family != windows.AF_INET || route.Loopback != 0 {
			continue
		}
		nextHop := (*windows.RawSockaddrInet4)(unsafe.Pointer(&route.NextHop))
		// A PPPoE default route is on-link: traffic goes to the peer directly.
		if nextHop.Addr == [4]byte{} && !adapters[route.InterfaceIndex].pppoe {
			continue
		}
		metric := uint64(route.Metric) + uint64(adapters[route.InterfaceIndex].metric)
		if !c.Routed || metric < c.Metric {
			c.Routed, c.Metric = true, metric
		}
	}
	name, _ := bestUplink(candidates)
	return name
}

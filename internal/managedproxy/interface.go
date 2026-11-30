package managedproxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
	"go.yaml.in/yaml/v3"
)

var (
	runDarwinNetworksetup = func(ctx context.Context) ([]byte, error) {
		return exec.CommandContext(ctx, "/usr/sbin/networksetup", "-listallhardwareports").Output()
	}
	runDarwinRoute = func(ctx context.Context) ([]byte, error) {
		return exec.CommandContext(ctx, "/sbin/route", "-n", "get", "default").Output()
	}
	runDarwinScutilNWI = func(ctx context.Context) ([]byte, error) {
		return exec.CommandContext(ctx, "/usr/sbin/scutil", "--nwi").Output()
	}
	listNetInterfaces = net.Interfaces
	netInterfaceAddrs = func(iface net.Interface) ([]net.Addr, error) {
		return iface.Addrs()
	}
)

// PhysicalInterface uses the system's preferred reachable IPv4 hardware port.
// A route through utun is not a physical uplink, even when it is the default.
func PhysicalInterface(ctx context.Context) (string, error) {
	if runtime.GOOS == "windows" {
		return windowsPhysicalInterface(ctx)
	}
	if runtime.GOOS == "linux" {
		return linuxPhysicalInterface(ctx)
	}
	if runtime.GOOS != "darwin" {
		return "", errors.New("物理网卡识别当前支持 macOS")
	}
	return darwinPhysicalInterface(ctx)
}

func darwinPhysicalInterface(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	hardware, err := runDarwinNetworksetup(ctx)
	if err != nil {
		return "", errors.New("无法读取物理网卡，请检查主机网络后重试")
	}
	route, _ := runDarwinRoute(ctx)
	nwi, err := runDarwinScutilNWI(ctx)
	if err != nil {
		return "", errors.New("无法读取系统网络状态，请检查主机网络或重启 Cage lite 后重试")
	}
	usable := map[string]bool{}
	interfaces, err := listNetInterfaces()
	if err != nil {
		return "", err
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, _ := iface.Addrs()
		for _, address := range addresses {
			ip, _, err := net.ParseCIDR(address.String())
			if err == nil && ip.To4() != nil && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() {
				usable[iface.Name] = true
			}
		}
	}
	return selectPhysicalInterface(string(route), string(hardware), string(nwi), usable)
}

// macOS also exposes packet tunnels, bridges, VM links, AWDL and other
// service interfaces through network tools. They can carry an IPv4 address,
// but they are not a physical uplink and must not become the proxy's binding.
var macVirtualInterface = regexp.MustCompile(`(?i)^(?:utun|bridge|vmen|vmenet|vmnet|tap|lima|awdl|llw|p2p|gif|stf|anpi|ap)[0-9]+$`)

func isVirtualMACInterface(name string) bool {
	return macVirtualInterface.MatchString(name)
}

func selectPhysicalInterface(route, hardware, nwi string, usable map[string]bool) (string, error) {
	if strings.TrimSpace(nwi) == "" {
		return "", errors.New("无法读取系统网络状态，请检查主机网络或重启 Cage lite 后重试")
	}
	candidates := map[string]*uplink{}
	for _, line := range strings.Split(hardware, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "Device:" {
			candidates[fields[1]] = &uplink{Name: fields[1], Physical: !isVirtualMACInterface(fields[1]), IPv4: usable[fields[1]]}
		}
	}
	// scutil lists interfaces in network priority order. Only its reachable
	// IPv4 section is relevant to the proxy's IPv4 infrastructure transport.
	inIPv4, listed := false, ""
	position := uint64(0)
	for _, line := range strings.Split(nwi, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "IPv4 network interface information") {
			inIPv4 = true
		} else if strings.HasPrefix(line, "IPv6 network interface information") {
			break
		}
		if !inIPv4 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[1] == ":" && fields[2] == "flags" {
			listed = fields[0]
		}
		if c := candidates[listed]; c != nil && !c.Routed && strings.HasPrefix(line, "reach") && strings.Contains(line, "(Reachable)") {
			position++
			c.Routed, c.Metric = true, position
		}
	}
	// The interface of the default route comes before the priority order.
	for _, line := range strings.Split(route, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "interface:" {
			if c := candidates[fields[1]]; c != nil {
				c.Metric = 0
			}
		}
	}
	if name, ok := bestUplink(candidates); ok {
		return name, nil
	}
	return "", usererror.Because("原因是找不到可用的物理 IPv4 网卡", "连接网络后重试", nil)
}

// BindInterface changes only the core's host transport. MATCH routing and
// proxy credentials remain intact; this does not create a guest direct route.
// Direct proxy nodes whose literal server IP is routed via Tailscale or a
// directly attached private subnet on another host interface get a per-node
// interface-name so they follow the host's route to that node while DNS and
// public proxy nodes remain pinned to the physical uplink.
func BindInterface(data []byte, name string) ([]byte, error) {
	if name == "" {
		return nil, errors.New("缺少物理网卡，不能启动代理")
	}
	var config map[string]any
	if err := yaml.Unmarshal(data, &config); err != nil || config == nil {
		return nil, errors.New("代理运行配置无效")
	}
	config["interface-name"] = name
	// Older imports may carry a node-level binding, which overrides the global.
	// This pass writes the runtime copy of every node, so nodes imported by
	// earlier versions also get their SSH host key algorithms here.
	var resolver *nodeInterfaceResolver
	if nodes, ok := config["proxies"].([]any); ok {
		for _, item := range nodes {
			if node, ok := item.(map[string]any); ok {
				server, _ := node["server"].(string)
				dialerProxy, _ := node["dialer-proxy"].(string)
				// The runtime keeps a local address only for an allowed relay,
				// which dials the loopback interface instead of the uplink.
				if server == localRelayHost && dialerProxy == "" {
					node["interface-name"] = loopbackInterface()
				} else if routed := resolveNodeInterface(server, dialerProxy, name, &resolver); routed != "" {
					node["interface-name"] = routed
				} else if _, bound := node["interface-name"]; bound {
					node["interface-name"] = name
				}
				pinSSHHostKeyAlgorithms(node)
			}
		}
	}
	return yaml.Marshal(config)
}

func BoundInterface(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var config struct {
		Interface string           `yaml:"interface-name"`
		Proxies   []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return "", err
	}
	local := newLocalServers()
	relays := relaysBeside(path)
	for _, proxy := range config.Proxies {
		server, _ := proxy["server"].(string)
		if local.contains(server) && !relays.relay(proxy, "interface-name") {
			return "", ErrLocalProxyNode
		}
	}
	return config.Interface, nil
}

// BindingMatches reports whether the runtime config at path matches both the
// expected physical uplink and any per-node host route interfaces (such as
// Tailscale or directly attached private subnets) for direct proxy nodes.
func BindingMatches(path, physical string) bool {
	if physical == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var config struct {
		Interface string           `yaml:"interface-name"`
		Proxies   []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil || config.Interface != physical {
		return false
	}
	local := newLocalServers()
	relays := relaysBeside(path)
	var resolver *nodeInterfaceResolver
	for _, proxy := range config.Proxies {
		server, _ := proxy["server"].(string)
		dialerProxy, dialerOK := routeString(proxy, "dialer-proxy")
		have, haveOK := routeString(proxy, "interface-name")
		// A malformed route field never matches (upstream #1090).
		if !dialerOK || !haveOK {
			return false
		}
		if local.contains(server) {
			if !relays.relay(proxy, "interface-name") || have != loopbackInterface() {
				return false
			}
			continue
		}
		want := resolveNodeInterface(server, dialerProxy, physical, &resolver)
		if have == physical {
			have = ""
		}
		if have != want {
			return false
		}
	}
	return true
}

// InterfaceAvailable reports whether the named host interface currently exists,
// is up and running (carrier active), is not loopback, and holds at least one
// routable IPv4 address. It uses in-process OS calls only (no subprocesses).
func InterfaceAvailable(name string) bool {
	if name == "" {
		return false
	}
	interfaces, err := listNetInterfaces()
	if err != nil {
		return false
	}
	for _, iface := range interfaces {
		if iface.Name != name || iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagRunning == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := netInterfaceAddrs(iface)
		if err != nil {
			return false
		}
		for _, address := range addresses {
			ip, _, err := net.ParseCIDR(address.String())
			if err == nil && ip.To4() != nil && !ip.IsLinkLocalUnicast() && !ip.IsLoopback() && !ip.IsUnspecified() {
				return true
			}
		}
		return false
	}
	return false
}

// StaleInterfaceError reports that the proxy core's runtime config is bound to
// an interface or per-node host route that no longer matches the host's current
// network uplink.
type StaleInterfaceError struct {
	Bound   string
	Current string
}

func (e *StaleInterfaceError) Error() string {
	if e.Bound != "" && e.Current != "" && e.Bound != e.Current {
		return fmt.Sprintf("代理核心当前绑定的出口网卡（%s）已失效或不再是默认物理网卡（当前为 %s）；请重启代理核心以重新绑定", e.Bound, e.Current)
	}
	return "代理核心当前绑定的出口网卡或节点路由接口已变化；请重启代理核心以重新绑定"
}

// CheckInterfaceBinding verifies that the runtime config at configPath still
// matches the host's current physical uplink and per-node host routes.
func CheckInterfaceBinding(ctx context.Context, configPath string) error {
	return checkInterfaceBindingWith(ctx, configPath, PhysicalInterface, BindingMatches)
}

func checkInterfaceBindingWith(
	ctx context.Context,
	configPath string,
	physical func(context.Context) (string, error),
	matches func(string, string) bool,
) error {
	bound, err := BoundInterface(configPath)
	if err != nil {
		return err
	}
	current, err := physical(ctx)
	if err != nil {
		return err
	}
	if !matches(configPath, current) {
		return &StaleInterfaceError{Bound: bound, Current: current}
	}
	return nil
}

// routeString reads a node's routing field: absent is "", and anything but a
// string is malformed.
func routeString(proxy map[string]any, key string) (string, bool) {
	value, present := proxy[key]
	if !present || value == nil {
		return "", true
	}
	text, ok := value.(string)
	return text, ok
}

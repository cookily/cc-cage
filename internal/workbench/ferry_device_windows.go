//go:build windows

package workbench

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

// machineID is Windows' MachineGuid, set when Windows is installed. The 64-bit
// view is read so a 32-bit process would see the same value.
func machineID() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return ""
	}
	defer key.Close()
	value, _, err := key.GetStringValue("MachineGuid")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

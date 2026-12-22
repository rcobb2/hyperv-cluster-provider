package api

import (
	"strings"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// NormalizePath lower-cases a Windows path, treats '/' as '\' and drops any
// trailing separators, so that `D:\VMs\`, `d:/vms` and `D:\VMs` compare equal.
func NormalizePath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.ReplaceAll(p, "/", `\`)
	p = strings.TrimRight(p, `\`)
	return strings.ToLower(p)
}

// PathsEqual reports whether two Windows paths are the same ignoring case and
// trailing separators.
func PathsEqual(a, b string) bool {
	return NormalizePath(a) == NormalizePath(b)
}

// DiffSuppressPath suppresses diffs between paths that differ only by case,
// slash direction or trailing separators.
func DiffSuppressPath(key, old, new string, d *schema.ResourceData) bool {
	return PathsEqual(old, new)
}

// NormalizeMacAddress returns a MAC address as 12 upper-case hex digits with
// no separators. Accepts ':', '-' and '.' separators in any case. Input that
// is not a 12-digit hex string is returned upper-cased and stripped, so that
// it still compares unequal to a valid MAC.
func NormalizeMacAddress(mac string) string {
	mac = strings.TrimSpace(mac)
	for _, sep := range []string{":", "-", "."} {
		mac = strings.ReplaceAll(mac, sep, "")
	}
	return strings.ToUpper(mac)
}

// MacAddressesEqual compares two MAC addresses ignoring case and separators.
func MacAddressesEqual(a, b string) bool {
	return NormalizeMacAddress(a) == NormalizeMacAddress(b)
}

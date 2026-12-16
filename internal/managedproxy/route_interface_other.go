//go:build !linux

package managedproxy

func isOSLocalVirtualInterface(string) bool {
	return false
}

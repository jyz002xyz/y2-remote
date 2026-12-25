//go:build !linux

package vpnnet

// findLink is implemented on Linux only.
func findLink(string) (*link, error) { return nil, ErrUnsupported }

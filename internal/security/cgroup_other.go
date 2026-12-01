//go:build !linux

package security

// ApplyTenantCgroup is a no-op on non-Linux hosts.
func ApplyTenantCgroup(_ string, _, _, _ int) error {
	return nil
}

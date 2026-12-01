//go:build !linux

package workercontrol

// LoadSigner fails closed where descriptor-relative, no-follow traversal is not
// implemented. Production credential loading requires Linux.
func LoadSigner(_ string, _ uint32, _ string) (*Signer, error) {
	return nil, ErrKey
}

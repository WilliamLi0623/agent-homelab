package opsmcp

import (
	"crypto/sha256"
	"io"
	"os"
)

// Pins bind both inode identity/metadata and contents. Consumers use only
// validated in-memory values or service-private copies, never these source paths.
type trustInput struct {
	path, input string
	info        os.FileInfo
	digest      [sha256.Size]byte
	directory   bool
}

type trustBundle struct{ inputs []trustInput }

func readTrustInput(path, input string, directory bool) ([]byte, trustInput, error) {
	f, err := openTrustPath(path, directory)
	if err != nil {
		return nil, trustInput{}, &ConfigError{input}
	}
	defer f.Close()
	return pinTrustHandle(f, path, input, directory)
}

func pinTrustHandle(f *os.File, path, input string, directory bool) ([]byte, trustInput, error) {
	fail := func() ([]byte, trustInput, error) { return nil, trustInput{}, &ConfigError{input} }
	info, err := f.Stat()
	if err != nil {
		return fail()
	}
	var data []byte
	if !directory {
		data, err = io.ReadAll(io.LimitReader(f, (1<<20)+1))
		if err != nil || len(data) == 0 || len(data) > 1<<20 {
			return fail()
		}
	}
	after, err := f.Stat()
	if err != nil || !sameTrustMetadata(info, after) {
		return fail()
	}
	return data, trustInput{path: path, input: input, info: info, digest: sha256.Sum256(data), directory: directory}, nil
}

func (p trustInput) matches(now trustInput) bool {
	if p.info == nil || now.info == nil || !os.SameFile(p.info, now.info) || p.info.Mode() != now.info.Mode() {
		return false
	}
	// Directories may acquire entries; only identity and policy are pinned.
	return p.directory || sameTrustMetadata(p.info, now.info) && p.digest == now.digest
}

func (b *trustBundle) validate() error {
	if b == nil || len(b.inputs) == 0 {
		return &ConfigError{"trust_bundle"}
	}
	for _, pin := range b.inputs {
		_, current, err := readTrustInput(pin.path, pin.input, pin.directory)
		if err != nil || !pin.matches(current) {
			return &ConfigError{pin.input}
		}
	}
	return nil
}

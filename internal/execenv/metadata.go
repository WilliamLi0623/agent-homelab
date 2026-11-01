package execenv

// Metadata is the typed, checked FH-3 evidence. Callers must never expose
// Size (or a digest) for secret files.
type Metadata struct {
	UID, GID, Mode uint32
	Nlink          uint64
	Size           int64
}

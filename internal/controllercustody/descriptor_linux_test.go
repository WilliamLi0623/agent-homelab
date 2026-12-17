//go:build linux

package controllercustody

import (
	"context"
	"io"
	"os"
	"testing"
)

func TestVerifyOpenedDescriptorSurvivesPathRebindingAndPreservesOffset(t *testing.T) {
	t.Parallel()
	binary, path, artifact, _ := bundleFixture(t)
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Seek(7, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".held"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("foreign pathname bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyBundleFile(context.Background(), binary, file, artifact); err != nil {
		t.Fatal("opened descriptor was replaced by its pathname", err)
	}
	if offset, err := file.Seek(0, io.SeekCurrent); err != nil || offset != 7 {
		t.Fatalf("borrowed offset changed: %d %v", offset, err)
	}
	if err := VerifyBundle(context.Background(), binary, path, artifact); err == nil {
		t.Fatal("path API accepted substituted bytes")
	}
}

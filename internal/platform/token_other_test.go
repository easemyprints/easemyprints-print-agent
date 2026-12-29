//go:build !windows

package platform

import (
	"os"
	"path/filepath"
	"testing"
)

// Token atomic write: tmp+rename, overwrite sahi, tmp bacha nahi.
func TestSaveTokenAtomic(t *testing.T) {
	o := &Other{DataDir: t.TempDir()}
	if err := o.SaveToken("tok-1"); err != nil {
		t.Fatal(err)
	}
	if err := o.SaveToken("tok-2"); err != nil {
		t.Fatal(err)
	}
	got, err := o.LoadToken()
	if err != nil || got != "tok-2" {
		t.Fatalf("token=%q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(o.DataDir, "token.txt.tmp")); !os.IsNotExist(err) {
		t.Fatal("tmp file bachi reh gayi")
	}
}

package syslinuxgo_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"

	syslinux "github.com/131/syslinux-go"
)

// This fixture is produced by the official 6.03 mtools installer on a
// disposable FAT32 image. No system disk, formatter or installed loader is
// needed by the Go test itself.
func TestPatchFAT32MatchesReference(t *testing.T) {
	root := os.Getenv("SYSLINUX_GO_REFERENCE")
	assets := os.Getenv("SYSLINUX_GO_TEST_ASSETS")
	if root == "" || assets == "" {
		t.Skip("set SYSLINUX_GO_REFERENCE and SYSLINUX_GO_TEST_ASSETS for the 6.03 image comparison")
	}
	read := func(dir, name string) []byte {
		t.Helper()
		s, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	loader := read(assets, "ldlinux.sys")
	templateBytes := read(assets, "ldlinux.bss")
	before := read(root, "before-bpb.bin")
	if len(templateBytes) != 512 || len(before) != 512 {
		t.Fatal("boot sectors must be 512 bytes")
	}
	templates := syslinux.Templates{Loader: loader, BootSector: [512]byte(templateBytes)}
	file, err := syslinux.InitialLoader(templates)
	if err != nil {
		t.Fatal(err)
	}
	allocation, err := syslinux.MapImageFile(t.Context(), syslinux.ImageTarget{Path: filepath.Join(root, "ref.img"), Partition: 1}, "syslinux/ldlinux.sys")
	if err != nil {
		t.Fatal(err)
	}
	if allocation.Size != int64(len(file)) {
		t.Fatalf("initial file size: Go %d, reference %d", len(file), allocation.Size)
	}
	var sectors []uint64
	for _, e := range allocation.Extents {
		for step := int64(0); step < e.Count; step++ {
			sectors = append(sectors, uint64(e.Start+step))
		}
	}
	patch, err := syslinux.PatchFAT32(templates, [512]byte(before), sectors)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string][]byte{"ref-bpb.bin": patch.BootSector[:], "ref-loader.sys": patch.Loader} {
		want := read(root, name)
		if !bytes.Equal(got, want) {
			for i := 0; i < min(len(got), len(want)); i++ {
				if got[i] != want[i] {
					t.Logf("%s first difference at byte %d: Go %02x, reference %02x", name, i, got[i], want[i])
					break
				}
			}
			t.Errorf("%s differs from the reference", name)
		}
	}
	if !bytes.Equal(patch.BootSector[11:90], before[11:90]) {
		t.Fatal("patch changed the FAT32 BPB")
	}
	bad := slices.Clone(sectors)
	bad[0] = bad[1]
	if _, err := syslinux.PatchFAT32(templates, [512]byte(before), bad); err == nil {
		t.Fatal("accepted a duplicate sector")
	}
	bad[0] = 1
	if _, err := syslinux.PatchFAT32(templates, [512]byte(before), bad); err == nil {
		t.Fatal("accepted a sector before the data area")
	}
	if _, err := syslinux.PatchFAT32(templates, [512]byte(before), sectors[:len(sectors)-1]); err == nil {
		t.Fatal("accepted the wrong file length")
	}
	// The same path must retain allocation order, not sort by disk position.
	fragmented := slices.Clone(sectors)
	fragmented[1], fragmented[3] = fragmented[3], fragmented[1]
	patch, err = syslinux.PatchFAT32(templates, [512]byte(before), fragmented)
	if err != nil || binary.LittleEndian.Uint64(patch.Loader[494:]) != fragmented[1] {
		t.Fatalf("fragmented allocation was not preserved in file order: %v", err)
	}
	if len(file) != len(patch.Loader) || !bytes.Equal(file[:len(loader)], loader) {
		t.Fatal("patch changed the initial template or the allocated file length")
	}
}

func TestInitialLoaderRejectsDifferentTemplates(t *testing.T) {
	if _, err := syslinux.InitialLoader(syslinux.Templates{}); err == nil {
		t.Fatal("accepted missing Syslinux assets")
	}
}

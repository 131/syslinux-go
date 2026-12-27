package syslinuxgo_test

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	syslinux "github.com/131/syslinux-go"
)

const (
	sectorSize = 512
	startLBA   = 2048
	lengthLBA  = 70000
	serial     = 0x1234abcd
)

func makeImage(t *testing.T, name string, changed bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate((startLBA + lengthLBA + 1) * sectorSize); err != nil {
		t.Fatal(err)
	}
	var mbr, boot [sectorSize]byte
	mbr[510], mbr[511], boot[510], boot[511] = 0x55, 0xaa, 0x55, 0xaa
	mbr[446+4] = 0x0c
	le := binary.LittleEndian
	le.PutUint32(mbr[446+8:], startLBA)
	le.PutUint32(mbr[446+12:], lengthLBA)
	le.PutUint16(boot[11:], sectorSize)
	boot[13] = 1
	le.PutUint16(boot[14:], 32)
	boot[16] = 2
	le.PutUint32(boot[28:], startLBA)
	le.PutUint32(boot[32:], lengthLBA)
	le.PutUint32(boot[36:], 550)
	le.PutUint32(boot[44:], 2)
	boot[66] = 0x29
	le.PutUint32(boot[67:], serial)
	write := func(data []byte, offset int64) {
		t.Helper()
		if _, err := f.WriteAt(data, offset); err != nil {
			t.Fatal(err)
		}
	}
	if changed {
		mbr[0], mbr[440], mbr[444], mbr[446] = 1, 1, 1, 0x80
		mbr[446+1] = 1 // CHS change does not change layout, but must be reported.
		write([]byte{1}, (startLBA+5)*sectorSize)
		write([]byte{1}, (startLBA+lengthLBA)*sectorSize)
	}
	write(mbr[:], 0)
	write(boot[:], startLBA*sectorSize)
	return path
}

func TestCompareImagesReportsBoundsAndPartitionMetadata(t *testing.T) {
	before := syslinux.ImageTarget{Path: makeImage(t, "before.img", false), Partition: 1}
	after := syslinux.ImageTarget{Path: makeImage(t, "after.img", true), Partition: 1}
	result, err := syslinux.CompareImages(t.Context(), before, after)
	if err != nil {
		t.Fatal(err)
	}
	if !result.MBRChanged || !result.MBRDiskIdentifierChanged || !result.MBRReservedBytesChanged ||
		!result.SelectedActiveFlagChanged || !result.PartitionTableChanged || result.PartitionSectorsChanged != 1 || result.OtherSectorsChanged != 1 {
		t.Fatalf("unexpected differences: %+v", result)
	}
	if _, err := syslinux.CompareImages(t.Context(), before, before); err == nil {
		t.Fatal("comparison accepted the same file twice")
	}
}

func TestInspectImageValidatesFileAndExpectedSerial(t *testing.T) {
	path := makeImage(t, "valid.img", false)
	got, err := syslinux.InspectImage(t.Context(), syslinux.ImageTarget{Path: path, Partition: 1})
	if err != nil || got.VolumeSerial != serial || got.PartitionOffset != startLBA*sectorSize {
		t.Fatalf("layout = %+v, %v", got, err)
	}
	incorrect := uint32(42)
	if _, err := syslinux.InspectImage(t.Context(), syslinux.ImageTarget{Path: path, Partition: 1, FAT32Serial: &incorrect}); err == nil {
		t.Fatal("accepted the wrong volume serial")
	}
	if _, err := syslinux.InspectImage(t.Context(), syslinux.ImageTarget{Path: filepath.Dir(path), Partition: 1}); err == nil {
		t.Fatal("accepted a directory as an image")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := syslinux.InspectImage(ctx, syslinux.ImageTarget{Path: path, Partition: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation not propagated: %v", err)
	}
}

func TestMapImageFileReportsVolumeRelativeExtents(t *testing.T) {
	path := makeImage(t, "loader.img", false)
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	write := func(data []byte, offset int64) {
		t.Helper()
		if _, err := f.WriteAt(data, offset); err != nil {
			t.Fatal(err)
		}
	}
	const dataStart = 32 + 2*550
	var entry [32]byte
	copy(entry[:], "LDLINUX SYS")
	entry[11] = 0x20
	binary.LittleEndian.PutUint16(entry[26:], 5)
	binary.LittleEndian.PutUint32(entry[28:], 700)
	write(entry[:], (startLBA+dataStart)*sectorSize)
	for cluster, next := range map[int64]uint32{5: 20, 20: 0x0fffffff} {
		var link [4]byte
		binary.LittleEndian.PutUint32(link[:], next)
		write(link[:], (startLBA+32)*sectorSize+4*cluster)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := syslinux.MapImageFile(t.Context(), syslinux.ImageTarget{Path: path, Partition: 1}, "ldlinux.sys")
	if err != nil || got.Layout.PartitionOffset != startLBA*sectorSize || got.Size != 700 || len(got.Extents) != 2 ||
		got.Extents[0] != (syslinux.SectorExtent{Start: dataStart + 3, Count: 1}) ||
		got.Extents[1] != (syslinux.SectorExtent{Start: dataStart + 18, Count: 1}) {
		t.Fatalf("file map: %+v, %v", got, err)
	}
}

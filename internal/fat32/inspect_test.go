package fat32

import (
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
)

const (
	testStart   = 2048
	testSectors = 70000
	testSize    = int64(testStart+testSectors) * 512
	testSerial  = 0x1234abcd
)

// A sparse in-memory fixture exposes only the two sectors Inspect should read.
type image map[int64][]byte

func (img image) ReadAt(p []byte, off int64) (int, error) {
	n := copy(p, img[off])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func testImage(slot int) (image, []byte, []byte) {
	mbr, boot := make([]byte, 512), make([]byte, 512)
	mbr[510], mbr[511] = 0x55, 0xaa
	boot[510], boot[511] = 0x55, 0xaa
	entry := mbr[446+(slot-1)*16:][:16]
	entry[4] = 0x0c
	le := binary.LittleEndian
	le.PutUint32(entry[8:], testStart)
	le.PutUint32(entry[12:], testSectors)
	le.PutUint16(boot[11:], 512)
	boot[13] = 1
	le.PutUint16(boot[14:], 32)
	boot[16] = 2
	le.PutUint32(boot[28:], testStart)
	le.PutUint32(boot[32:], testSectors)
	le.PutUint32(boot[36:], 550)
	le.PutUint32(boot[44:], 2)
	boot[66] = 0x29
	le.PutUint32(boot[67:], testSerial)
	return image{0: mbr, testStart * 512: boot}, entry, boot
}

func TestInspect(t *testing.T) {
	for slot := 1; slot <= 4; slot++ {
		img, entry, _ := testImage(slot)
		if slot%2 == 0 {
			entry[0], entry[4] = 0x80, 0x0b
		}
		got, err := Inspect(img, testSize, slot)
		want := Layout{Partition: slot, PartitionOffset: testStart * 512, PartitionSize: testSectors * 512, SectorSize: 512, VolumeSerial: testSerial}
		if err != nil || got != want {
			t.Errorf("slot %d: got %+v, %v; want %+v", slot, got, err, want)
		}
	}
}

func TestInspectRejectsInvalidGeometry(t *testing.T) {
	le := binary.LittleEndian
	for _, tt := range []struct {
		name   string
		mutate func(entry, boot []byte)
		want   string
	}{
		{"non-FAT32 type", func(e, _ []byte) { e[4] = 0x0e }, "not primary FAT32"},
		{"bad boot flag", func(e, _ []byte) { e[0] = 1 }, "boot flag"},
		{"zero start", func(e, _ []byte) { le.PutUint32(e[8:], 0) }, "invalid extent"},
		{"zero length", func(e, _ []byte) { le.PutUint32(e[12:], 0) }, "invalid extent"},
		{"large LBA", func(e, _ []byte) { le.PutUint32(e[8:], 0xffffffff) }, "invalid extent"},
		{"large length", func(e, _ []byte) { le.PutUint32(e[12:], 0xffffffff) }, "invalid extent"},
		{"bad boot signature", func(_, b []byte) { b[511] = 0 }, "signature"},
		{"other logical sector size", func(_, b []byte) { le.PutUint16(b[11:], 4096) }, "512-byte"},
		{"BPB length mismatch", func(_, b []byte) { le.PutUint32(b[32:], testSectors-1) }, "disagrees"},
		{"BPB start mismatch", func(_, b []byte) { le.PutUint32(b[28:], testStart+1) }, "disagrees"},
		{"legacy BPB field", func(_, b []byte) { le.PutUint16(b[22:], 1) }, "version 0.0"},
		{"FAT version", func(_, b []byte) { le.PutUint16(b[42:], 1) }, "version 0.0"},
		{"invalid cluster size", func(_, b []byte) { b[13] = 3 }, "invalid BPB"},
		{"zero reserved sectors", func(_, b []byte) { le.PutUint16(b[14:], 0) }, "invalid BPB"},
		{"oversized FAT", func(_, b []byte) { le.PutUint32(b[36:], 0xffffffff) }, "no room"},
		{"too few clusters", func(_, b []byte) { b[13] = 2 }, "cluster count"},
		{"undersized FAT", func(_, b []byte) { le.PutUint32(b[36:], 20) }, "too small"},
		{"root beyond data area", func(_, b []byte) { le.PutUint32(b[44:], testSectors) }, "root cluster"},
		{"missing serial signature", func(_, b []byte) { b[66] = 0 }, "volume serial"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			img, entry, boot := testImage(1)
			tt.mutate(entry, boot)
			if got, err := Inspect(img, testSize, 1); err == nil || !strings.Contains(err.Error(), tt.want) || got != (Layout{}) {
				t.Fatalf("got %+v, %v; want zero layout and error containing %q", got, err, tt.want)
			}
		})
	}
}

func TestInspectBounds(t *testing.T) {
	img, _, _ := testImage(1)
	for _, tt := range []struct {
		size int64
		slot int
	}{
		{testSize, 0}, {testSize, 5}, {-1, 1}, {511, 1}, {testSize - 1, 1}, {testSize, 2},
	} {
		if _, err := Inspect(img, tt.size, tt.slot); err == nil {
			t.Errorf("accepted size %d and slot %d", tt.size, tt.slot)
		}
	}

	img[0][511] = 0
	if _, err := Inspect(img, testSize, 1); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Errorf("bad MBR signature: got %v", err)
	}
}

func TestInspectOverlappingPartition(t *testing.T) {
	img, entry, _ := testImage(1)
	other := img[0][462:478]
	copy(other, entry)
	if _, err := Inspect(img, testSize, 1); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Errorf("overlapping partition: got %v", err)
	}

	binary.LittleEndian.PutUint32(other[8:], testStart-1)
	binary.LittleEndian.PutUint32(other[12:], 1)
	if _, err := Inspect(img, testSize, 1); err != nil {
		t.Errorf("adjacent partition: got %v", err)
	}
}

func TestInspectShortReads(t *testing.T) {
	for _, offset := range []int64{0, testStart * 512} {
		img, _, _ := testImage(1)
		img[offset] = img[offset][:511]
		if _, err := Inspect(img, testSize, 1); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("short sector at %d: got %v; want unexpected EOF", offset, err)
		}
	}
}

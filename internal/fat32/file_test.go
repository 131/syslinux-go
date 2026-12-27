package fat32

import (
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
)

const fixtureDataStart = 32 + 2*550
const eoc = 0x0fffffff

func fileFixture(t *testing.T) (image, Layout, func(uint32, uint32)) {
	t.Helper()
	img, _, boot := testImage(1)
	le := binary.LittleEndian
	le.PutUint16(boot[40:], 0x81) // Mirroring disabled: use the second FAT.
	entry := func(name string, attr byte, cluster uint16, size uint32) []byte {
		data := make([]byte, 512)
		copy(data, name)
		data[11] = attr
		le.PutUint16(data[26:], cluster)
		le.PutUint32(data[28:], size)
		return data
	}
	img[(testStart+fixtureDataStart)*512] = entry("SYSLINUX   ", 0x10, 5, 0)
	img[(testStart+fixtureDataStart+3)*512] = entry("LDLINUX SYS", 0x20, 21, 1201)
	put := func(cluster, next uint32) {
		at := int64(cluster) * 4
		offset := (testStart+32+550)*512 + at/512*512
		if img[offset] == nil {
			img[offset] = make([]byte, 512)
		}
		le.PutUint32(img[offset][at%512:], next)
	}
	put(21, 8)
	put(8, 9)
	put(9, eoc)
	layout, err := Inspect(img, testSize, 1)
	if err != nil {
		t.Fatal(err)
	}
	return img, layout, put
}

func TestMapFileFollowsFragmentationInFileOrder(t *testing.T) {
	img, layout, _ := fileFixture(t)
	got, err := MapFile(t.Context(), img, layout, "Syslinux/ldlinux.sys")
	want := File{Size: 1201, Extents: []Extent{{Start: fixtureDataStart + 19, Count: 1}, {Start: fixtureDataStart + 6, Count: 2}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("file map = %+v, %v; want %+v", got, err, want)
	}
}

func TestMapFileRejectsBadChains(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cluster, next uint32
		want          string
	}{
		{"cycle", 8, 21, "cycle"},
		{"short", 21, eoc, "shorter"},
		{"free cluster", 21, 0, "invalid FAT chain"},
		{"bad cluster", 8, 0x0ffffff7, "invalid FAT chain"},
		{"outside volume", 8, 70000, "invalid FAT chain"},
		{"long", 9, 10, "longer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			img, layout, put := fileFixture(t)
			put(tc.cluster, tc.next)
			got, err := MapFile(t.Context(), img, layout, "syslinux/ldlinux.sys")
			if err == nil || !strings.Contains(err.Error(), tc.want) || got.Size != 0 {
				t.Fatalf("file map = %+v, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestMapFileRejectsInvalidPaths(t *testing.T) {
	img, layout, _ := fileFixture(t)
	for _, path := range []string{"", "../ldlinux.sys", "/syslinux/ldlinux.sys", "syslinux", "syslinux/ldlinux.sys/foo", "syslinux/missing.sys"} {
		if _, err := MapFile(t.Context(), img, layout, path); err == nil {
			t.Errorf("accepted path %q", path)
		}
	}
}

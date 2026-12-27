// Package syslinuxgo inspects and compares raw images for a Syslinux BIOS port.
package syslinuxgo

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"

	"github.com/131/syslinux-go/internal/fat32"
)

// ImageTarget selects a primary FAT32 partition in a regular image file.
// A non-nil FAT32Serial is an expected volume serial, not a substitute for
// validating the file or partition geometry.
type ImageTarget struct {
	Path        string
	Partition   int
	FAT32Serial *uint32
}

// ImageLayout describes the selected FAT32 partition. Sizes and offsets are bytes.
type ImageLayout fat32.Layout

// SectorExtent counts contiguous logical sectors relative to the FAT32 volume.
// The last extent may include padding after the last logical byte of the file.
type SectorExtent struct {
	Start int64
	Count int64
}

// FileSectorMap describes the sectors occupied by a file in logical file order.
type FileSectorMap struct {
	Layout  ImageLayout
	Size    int64 // File size in bytes.
	Extents []SectorExtent
}

// MapImageFile follows the actual FAT32 allocation of an ASCII 8.3 file path
// such as syslinux/ldlinux.sys. It never modifies the image. Extents are not
// sorted by disk position: they describe the order in which to read the file.
func MapImageFile(ctx context.Context, target ImageTarget, path string) (FileSectorMap, error) {
	f, _, layout, err := openImage(ctx, target)
	if err != nil {
		return FileSectorMap{}, err
	}
	defer f.Close()
	file, err := fat32.MapFile(ctx, f, fat32.Layout(layout), path)
	if err != nil {
		return FileSectorMap{}, err
	}
	result := FileSectorMap{Layout: layout, Size: file.Size, Extents: make([]SectorExtent, len(file.Extents))}
	for i, extent := range file.Extents {
		result.Extents[i] = SectorExtent(extent)
	}
	return result, nil
}

// MapFAT32Volume returns the file allocation on an already verified, exclusively
// held FAT32 volume. The supplied reader starts at volume sector zero and may
// require 512-byte aligned reads. The caller owns the handle and all writes.
func MapFAT32Volume(ctx context.Context, r io.ReaderAt, size int64, serial uint32, path string) (int64, []SectorExtent, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	file, err := fat32.MapVolumeFile(ctx, r, size, serial, path)
	if err != nil {
		return 0, nil, err
	}
	extents := make([]SectorExtent, len(file.Extents))
	for i, extent := range file.Extents {
		extents[i] = SectorExtent(extent)
	}
	return file.Size, extents, nil
}

// Difference reports changes between two images with the same selected FAT32 layout.
// It does not establish whether either image boots or whether changes are correct.
type Difference struct {
	Layout                    ImageLayout
	MBRChanged                bool
	MBRDiskIdentifierChanged  bool
	MBRReservedBytesChanged   bool
	PartitionTableChanged     bool // Excludes the selected partition's active flag.
	SelectedActiveFlagChanged bool
	PartitionSectorsChanged   int64
	OtherSectorsChanged       int64
}

// InspectImage reads layout information without modifying the image.
func InspectImage(ctx context.Context, target ImageTarget) (ImageLayout, error) {
	f, _, layout, err := openImage(ctx, target)
	if err != nil {
		return ImageLayout{}, err
	}
	defer f.Close()
	return layout, nil
}

func openImage(ctx context.Context, target ImageTarget) (*os.File, os.FileInfo, ImageLayout, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, ImageLayout{}, err
	}
	listed, err := os.Lstat(target.Path)
	if err != nil {
		return nil, nil, ImageLayout{}, err
	}
	if !listed.Mode().IsRegular() {
		return nil, nil, ImageLayout{}, fmt.Errorf("target must be a regular image file")
	}
	f, err := os.Open(target.Path)
	if err != nil {
		return nil, nil, ImageLayout{}, err
	}
	fail := func(err error) (*os.File, os.FileInfo, ImageLayout, error) {
		_ = f.Close()
		return nil, nil, ImageLayout{}, err
	}
	opened, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if !opened.Mode().IsRegular() || !os.SameFile(listed, opened) {
		return fail(fmt.Errorf("image changed while opening"))
	}
	if opened.Size()%512 != 0 {
		return fail(fmt.Errorf("image size is not a multiple of a 512-byte sector"))
	}
	layout, err := fat32.Inspect(f, opened.Size(), target.Partition)
	if err != nil {
		return fail(err)
	}
	if want := target.FAT32Serial; want != nil && layout.VolumeSerial != *want {
		return fail(fmt.Errorf("FAT32 serial %08x does not match expected %08x", layout.VolumeSerial, *want))
	}
	return f, opened, ImageLayout(layout), nil
}

// CompareImages reads two distinct, stable images, e.g. copies made before and
// after a reference install. Changes are counted by 512-byte logical sector.
func CompareImages(ctx context.Context, before, after ImageTarget) (Difference, error) {
	a, aInfo, layout, err := openImage(ctx, before)
	if err != nil {
		return Difference{}, fmt.Errorf("before image: %w", err)
	}
	defer a.Close()
	b, bInfo, newLayout, err := openImage(ctx, after)
	if err != nil {
		return Difference{}, fmt.Errorf("after image: %w", err)
	}
	defer b.Close()
	if os.SameFile(aInfo, bInfo) {
		return Difference{}, fmt.Errorf("comparison requires two distinct image files")
	}
	if aInfo.Size() != bInfo.Size() || layout != newLayout {
		return Difference{}, fmt.Errorf("images do not have the same size and selected FAT32 layout")
	}

	const chunk = 1 << 20
	bufA, bufB := make([]byte, chunk), make([]byte, chunk)
	result := Difference{Layout: layout}
	sectorSize := layout.SectorSize
	for offset := int64(0); offset < aInfo.Size(); {
		if err := ctx.Err(); err != nil {
			return Difference{}, err
		}
		n := int(min(int64(chunk), aInfo.Size()-offset))
		if _, err := io.ReadFull(a, bufA[:n]); err != nil {
			return Difference{}, fmt.Errorf("read before image at %d: %w", offset, err)
		}
		if _, err := io.ReadFull(b, bufB[:n]); err != nil {
			return Difference{}, fmt.Errorf("read after image at %d: %w", offset, err)
		}
		if !bytes.Equal(bufA[:n], bufB[:n]) {
			for i := 0; i < n; i += sectorSize {
				sa, sb := bufA[i:i+sectorSize], bufB[i:i+sectorSize]
				if bytes.Equal(sa, sb) {
					continue
				}
				switch at := offset + int64(i); {
				case at == 0:
					result.compareMBR(sa, sb)
				case at >= layout.PartitionOffset && at < layout.PartitionOffset+layout.PartitionSize:
					result.PartitionSectorsChanged++
				default:
					result.OtherSectorsChanged++
				}
			}
		}
		offset += int64(n)
	}
	return result, nil
}

func (d *Difference) compareMBR(before, after []byte) {
	const tableStart, tableEnd, entrySize = 446, 510, 16
	flag := tableStart + (d.Layout.Partition-1)*entrySize
	d.MBRChanged = true
	d.MBRDiskIdentifierChanged = !bytes.Equal(before[440:444], after[440:444])
	d.MBRReservedBytesChanged = !bytes.Equal(before[444:tableStart], after[444:tableStart])
	d.SelectedActiveFlagChanged = before[flag] != after[flag]
	d.PartitionTableChanged = !bytes.Equal(before[tableStart:flag], after[tableStart:flag]) ||
		!bytes.Equal(before[flag+1:tableEnd], after[flag+1:tableEnd])
}

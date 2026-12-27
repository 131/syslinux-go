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

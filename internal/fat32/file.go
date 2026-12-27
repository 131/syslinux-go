package fat32

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Extent is a run of contiguous sectors, relative to the start of the volume.
type Extent struct {
	Start int64
	Count int64
}

type File struct {
	Size    int64
	Extents []Extent
}

type volume struct {
	r      io.ReaderAt
	offset int64
	geometry
}

// MapFile follows the FAT chain of a file named by its volume-relative short path.
// The layout must come from Inspect on the same stable image.
func MapFile(ctx context.Context, r io.ReaderAt, layout Layout, path string) (File, error) {
	boot, err := readSector(r, layout.PartitionOffset)
	if err != nil {
		return File{}, err
	}
	g, err := inspectBPB(boot[:], uint32(layout.PartitionOffset/sectorSize), uint32(layout.PartitionSize/sectorSize))
	if err != nil {
		return File{}, err
	}
	if g.serial != layout.VolumeSerial {
		return File{}, errors.New("volume serial changed while reading the image")
	}
	v := volume{r: r, offset: layout.PartitionOffset, geometry: g}
	return v.mapFile(ctx, path)
}

// MapVolumeFile uses an already verified, read-only view of a FAT32 partition.
func MapVolumeFile(ctx context.Context, r io.ReaderAt, size int64, serial uint32, path string) (File, error) {
	if size < sectorSize || size%sectorSize != 0 || size/sectorSize > 0xffffffff {
		return File{}, errors.New("invalid FAT32 volume size")
	}
	boot, err := readSector(r, 0)
	if err != nil {
		return File{}, err
	}
	g, err := inspectBPB(boot[:], binary.LittleEndian.Uint32(boot[28:32]), uint32(size/sectorSize))
	if err != nil {
		return File{}, err
	}
	if g.serial != serial {
		return File{}, errors.New("FAT32 serial does not match the selected volume")
	}
	return (volume{r: r, geometry: g}).mapFile(ctx, path)
}

func (v volume) mapFile(ctx context.Context, path string) (File, error) {
	parts := strings.Split(path, "/")
	names := make([][11]byte, len(parts))
	for i, part := range parts {
		name, err := shortName(part)
		if err != nil {
			return File{}, err
		}
		names[i] = name
	}
	cluster := v.root
	for i, name := range names {
		entry, err := v.find(ctx, cluster, name)
		if err != nil {
			return File{}, fmt.Errorf("%q: %w", parts[i], err)
		}
		if i < len(names)-1 {
			if !entry.directory {
				return File{}, fmt.Errorf("%q is not a directory", parts[i])
			}
			cluster = entry.cluster
			continue
		}
		if entry.directory {
			return File{}, fmt.Errorf("%q is a directory", path)
		}
		return v.mapEntry(ctx, entry)
	}
	return File{}, errors.New("empty FAT32 file path")
}

func shortName(part string) ([11]byte, error) {
	var name [11]byte
	base, extension, dot := strings.Cut(part, ".")
	if len(base) == 0 || len(base) > 8 || len(extension) > 3 || (dot && len(extension) == 0) {
		return name, fmt.Errorf("%q is not a supported FAT32 short name", part)
	}
	for _, c := range base + extension {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("_-~", c)) {
			return name, fmt.Errorf("%q is not a supported FAT32 short name", part)
		}
	}
	for i := range name {
		name[i] = ' '
	}
	copy(name[:8], strings.ToUpper(base))
	copy(name[8:], strings.ToUpper(extension))
	return name, nil
}

type dirEntry struct {
	cluster   uint32
	size      int64
	directory bool
}

func (v volume) clusterSector(cluster uint32) int64 {
	return v.dataStart + int64(cluster-2)*v.clusterSectors
}

func (v volume) next(cluster uint32) (uint32, error) {
	var sector [sectorSize]byte
	offset := int64(cluster) * 4
	if err := v.read(sector[:], v.fatStart*sectorSize+offset/sectorSize*sectorSize); err != nil {
		return 0, err
	}
	next := binary.LittleEndian.Uint32(sector[offset%sectorSize:]) & 0x0fffffff
	if next >= 0x0ffffff8 {
		return 0, nil // End of chain.
	}
	if next < 2 || next > v.lastCluster {
		return 0, fmt.Errorf("invalid FAT chain link %#x from cluster %#x", next, cluster)
	}
	return next, nil
}

func (v volume) read(buf []byte, offset int64) error {
	n, err := v.r.ReadAt(buf, v.offset+offset)
	if err == io.EOF {
		if n == len(buf) {
			return nil
		}
		return io.ErrUnexpectedEOF
	}
	if n != len(buf) && err == nil {
		return io.ErrUnexpectedEOF
	}
	return err
}

func (v volume) walk(ctx context.Context, cluster uint32, visit func(int64) (bool, error)) error {
	seen := make(map[uint32]struct{})
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if cluster < 2 || cluster > v.lastCluster {
			return fmt.Errorf("cluster %#x is outside the FAT32 data area", cluster)
		}
		if _, ok := seen[cluster]; ok {
			return fmt.Errorf("cycle in FAT32 chain at cluster %#x", cluster)
		}
		seen[cluster] = struct{}{}
		stop, err := visit(v.clusterSector(cluster))
		if stop || err != nil {
			return err
		}
		cluster, err = v.next(cluster)
		if err != nil || cluster == 0 {
			return err
		}
	}
}

func (v volume) find(ctx context.Context, cluster uint32, name [11]byte) (dirEntry, error) {
	var result dirEntry
	found := false
	data := make([]byte, v.clusterSectors*sectorSize)
	err := v.walk(ctx, cluster, func(sector int64) (bool, error) {
		if err := v.read(data, sector*sectorSize); err != nil {
			return false, err
		}
		for i := 0; i < len(data); i += 32 {
			entry := data[i : i+32]
			if entry[0] == 0 {
				return true, nil
			}
			attr := entry[11]
			if entry[0] == 0xe5 || attr&0x08 != 0 || !bytes.Equal(entry[:11], name[:]) {
				continue // Deleted, volume label, long-name entry, or another file.
			}
			le := binary.LittleEndian
			hi, lo := le.Uint16(entry[20:22]), le.Uint16(entry[26:28])
			result = dirEntry{cluster: uint32(hi&0x0fff)<<16 | uint32(lo), size: int64(le.Uint32(entry[28:32])), directory: attr&0x10 != 0}
			found = true
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return dirEntry{}, err
	}
	if !found {
		return dirEntry{}, errors.New("short name not found")
	}
	return result, nil
}

func (v volume) mapEntry(ctx context.Context, entry dirEntry) (File, error) {
	result := File{Size: entry.size}
	remaining := (entry.size + sectorSize - 1) / sectorSize
	if remaining == 0 {
		if entry.cluster != 0 {
			return File{}, errors.New("empty file has an allocated FAT32 chain")
		}
		return result, nil
	}
	err := v.walk(ctx, entry.cluster, func(sector int64) (bool, error) {
		if remaining == 0 {
			return false, errors.New("FAT32 chain is longer than the file size")
		}
		count := min(remaining, v.clusterSectors)
		extents := result.Extents
		if n := len(extents); n > 0 && extents[n-1].Start+extents[n-1].Count == sector {
			result.Extents[n-1].Count += count
		} else {
			result.Extents = append(extents, Extent{Start: sector, Count: count})
		}
		remaining -= count
		return false, nil // Check that the last allocated cluster terminates the chain.
	})
	if err != nil {
		return File{}, err
	}
	if remaining != 0 {
		return File{}, errors.New("FAT32 chain is shorter than the file size")
	}
	return result, nil
}

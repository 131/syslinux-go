// Package fat32 inspects FAT32 partitions in disk images.
package fat32

import (
	"encoding/binary"
	"fmt"
	"io"
)

const (
	sectorSize     = 512
	mbrTableOffset = 446
	mbrEntrySize   = 16
)

// Layout describes a selected primary FAT32 partition. Offsets and sizes are in bytes.
type Layout struct {
	Partition       int
	PartitionOffset int64
	PartitionSize   int64
	SectorSize      int
	VolumeSerial    uint32
}

// Inspect reads the MBR and the selected primary partition's FAT32 boot sector.
// The prototype supports raw images with 512-byte logical sectors. The caller
// supplies the image length and a one-based MBR partition number (1–4).
// Inspect checks header geometry, not the FAT contents or boot code.
func Inspect(r io.ReaderAt, size int64, partition int) (Layout, error) {
	if partition < 1 || partition > 4 {
		return Layout{}, fmt.Errorf("partition %d is outside 1–4", partition)
	}
	if size < sectorSize {
		return Layout{}, fmt.Errorf("image is too small for an MBR")
	}
	mbr, err := readSector(r, 0)
	if err != nil {
		return Layout{}, fmt.Errorf("read MBR: %w", err)
	}
	entry := mbrEntry(mbr[:], partition)
	if entry[4] != 0x0b && entry[4] != 0x0c {
		return Layout{}, fmt.Errorf("partition %d has type %#02x, not primary FAT32", partition, entry[4])
	}
	if entry[0] != 0 && entry[0] != 0x80 {
		return Layout{}, fmt.Errorf("partition %d has an invalid boot flag", partition)
	}
	le := binary.LittleEndian
	start, sectors := le.Uint32(entry[8:12]), le.Uint32(entry[12:16])
	// Widen before doing byte arithmetic: MBR LBAs and lengths are uint32.
	offset, length := int64(start)*sectorSize, int64(sectors)*sectorSize
	if start == 0 || sectors == 0 || offset+length > size {
		return Layout{}, fmt.Errorf("partition %d has an invalid extent for this image", partition)
	}
	for slot := 1; slot <= 4; slot++ {
		other := mbrEntry(mbr[:], slot)
		if slot == partition || other[4] == 0 {
			continue
		}
		otherOffset := int64(le.Uint32(other[8:12])) * sectorSize
		otherLength := int64(le.Uint32(other[12:16])) * sectorSize
		if otherLength != 0 && offset < otherOffset+otherLength && otherOffset < offset+length {
			return Layout{}, fmt.Errorf("partition %d overlaps partition %d", partition, slot)
		}
	}

	boot, err := readSector(r, offset)
	if err != nil {
		return Layout{}, fmt.Errorf("read partition %d boot sector: %w", partition, err)
	}
	geometry, err := inspectBPB(boot[:], start, sectors)
	if err != nil {
		return Layout{}, fmt.Errorf("partition %d: %w", partition, err)
	}
	return Layout{Partition: partition, PartitionOffset: offset, PartitionSize: length, SectorSize: sectorSize, VolumeSerial: geometry.serial}, nil
}

func mbrEntry(mbr []byte, slot int) []byte {
	at := mbrTableOffset + (slot-1)*mbrEntrySize
	return mbr[at : at+mbrEntrySize]
}

func readSector(r io.ReaderAt, offset int64) ([sectorSize]byte, error) {
	var sector [sectorSize]byte
	n, err := r.ReadAt(sector[:], offset)
	if n != len(sector) {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return sector, err
	}
	if err != nil && err != io.EOF {
		return sector, err
	}
	if sector[510] != 0x55 || sector[511] != 0xaa {
		return sector, fmt.Errorf("missing 0x55AA signature")
	}
	return sector, nil
}

type geometry struct {
	serial, root, lastCluster           uint32
	clusterSectors, fatStart, dataStart int64
}

func inspectBPB(boot []byte, start, sectors uint32) (geometry, error) {
	le := binary.LittleEndian
	if le.Uint16(boot[11:13]) != sectorSize {
		return geometry{}, fmt.Errorf("BPB must specify 512-byte logical sectors")
	}
	if le.Uint32(boot[28:32]) != start || le.Uint32(boot[32:36]) != sectors {
		return geometry{}, fmt.Errorf("BPB start or length disagrees with MBR partition")
	}
	if le.Uint16(boot[17:19]) != 0 || le.Uint16(boot[19:21]) != 0 || le.Uint16(boot[22:24]) != 0 || le.Uint16(boot[42:44]) != 0 {
		return geometry{}, fmt.Errorf("BPB does not describe FAT32 version 0.0")
	}

	clusterSectors := uint64(boot[13])
	reserved := uint64(le.Uint16(boot[14:16]))
	fatCount := uint64(boot[16])
	fatSectors := uint64(le.Uint32(boot[36:40]))
	if clusterSectors == 0 || clusterSectors > 128 || clusterSectors&(clusterSectors-1) != 0 || reserved == 0 || fatCount == 0 || fatSectors == 0 {
		return geometry{}, fmt.Errorf("invalid BPB cluster, reserved-sector or FAT geometry")
	}
	dataStart := reserved + fatCount*fatSectors
	if dataStart >= uint64(sectors) {
		return geometry{}, fmt.Errorf("FATs leave no room for the data area")
	}
	clusters := (uint64(sectors) - dataStart) / clusterSectors
	// Data clusters start at 2 and must not reach the reserved FAT32 values.
	if clusters < 65525 || clusters+1 > 0x0fffffef {
		return geometry{}, fmt.Errorf("cluster count %d is outside the FAT32 range", clusters)
	}
	if fatSectors*(sectorSize/4) < clusters+2 {
		return geometry{}, fmt.Errorf("FAT is too small for the data area")
	}
	root := uint64(le.Uint32(boot[44:48]))
	if root < 2 || root > clusters+1 {
		return geometry{}, fmt.Errorf("root cluster is outside the data area")
	}
	if boot[66] != 0x29 {
		return geometry{}, fmt.Errorf("missing extended BPB signature for volume serial")
	}
	active := uint64(0)
	if flags := le.Uint16(boot[40:42]); flags&0x80 != 0 {
		active = uint64(flags & 0x0f)
		if active >= fatCount {
			return geometry{}, fmt.Errorf("active FAT index is outside the FAT count")
		}
	}
	return geometry{
		serial: le.Uint32(boot[67:71]), root: uint32(root), lastCluster: uint32(clusters + 1),
		clusterSectors: int64(clusterSectors), fatStart: int64(reserved + active*fatSectors), dataStart: int64(dataStart),
	}, nil
}

// VolumeDataSectors returns the data area bounds in sectors relative to this
// FAT32 volume. It does not need an MBR or a block device.
func VolumeDataSectors(boot [sectorSize]byte) (first, limit uint64, err error) {
	if boot[510] != 0x55 || boot[511] != 0xaa {
		return 0, 0, fmt.Errorf("missing FAT32 boot sector signature")
	}
	le := binary.LittleEndian
	size := le.Uint32(boot[32:36])
	g, err := inspectBPB(boot[:], le.Uint32(boot[28:32]), size)
	if err != nil {
		return 0, 0, err
	}
	return uint64(g.dataStart), uint64(size), nil
}

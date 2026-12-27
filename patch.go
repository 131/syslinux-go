package syslinuxgo

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/131/syslinux-go/internal/fat32"
)

const (
	loaderDigest         = "3f1206e0cc45dbe180e73adaeb221bfc7d5a800095738549390379d7d0282ac3"
	bootTemplateDigest   = "8814e576abc1aa44dde943b0caaee833a5810142614adeeb4cc725e78a5045b7"
	bootSectorBytes      = 512
	loaderMagic          = 0x3eb202fe
	loaderPatchOffset    = 24
	loaderBootDirectory  = "syslinux"
	maximumExtentSectors = 127
)

// Templates contains the unmodified BIOS loader and sector template of the
// upstream Syslinux 6.03 build. They are supplied by the consumer.
type Templates struct {
	Loader     []byte
	BootSector [bootSectorBytes]byte
}

// VolumePatch contains bytes to persist in the existing loader allocation
// and the primary FAT32 volume boot sector. It contains no disk MBR data.
type VolumePatch struct {
	Loader     []byte
	BootSector [bootSectorBytes]byte
}

// InitialLoader returns the exact file content and size to allocate at
// syslinux/ldlinux.sys before resolving its physical sectors. It contains a
// non-patched loader and two initialized auxiliary records and is not bootable.
func InitialLoader(t Templates) ([]byte, error) {
	if !expectedArtifact(t.Loader, loaderDigest) || !expectedArtifact(t.BootSector[:], bootTemplateDigest) {
		return nil, errors.New("expected the unmodified BIOS templates from Syslinux 6.03")
	}
	aligned := loaderDataBytes(len(t.Loader))
	file := make([]byte, aligned+2*bootSectorBytes)
	copy(file, t.Loader)
	adv := file[aligned : aligned+bootSectorBytes]
	le := binary.LittleEndian
	le.PutUint32(adv[0:4], 0x5a2d2fa5)
	le.PutUint32(adv[4:8], 0xa3041767)
	le.PutUint32(adv[bootSectorBytes-4:], 0xdd28bf64)
	copy(file[aligned+bootSectorBytes:], adv)
	return file, nil
}

// PatchFAT32 returns the Syslinux-specific changes without performing I/O.
// allocation specifies exactly one volume-relative LBA per logical sector of
// the file returned by InitialLoader, in file order. The caller must preserve
// that allocation when writing the result and revalidate it before activation.
func PatchFAT32(t Templates, current [bootSectorBytes]byte, allocation []uint64) (VolumePatch, error) {
	file, err := InitialLoader(t)
	if err != nil {
		return VolumePatch{}, err
	}
	first, limit, err := fat32.VolumeDataSectors(current)
	if err != nil {
		return VolumePatch{}, err
	}
	if want := (len(file) + bootSectorBytes - 1) / bootSectorBytes; len(allocation) != want {
		return VolumePatch{}, fmt.Errorf("loader needs %d allocated sectors, got %d", want, len(allocation))
	}
	seen := make(map[uint64]bool, len(allocation))
	for _, sector := range allocation {
		if sector < first || sector >= limit || seen[sector] {
			return VolumePatch{}, fmt.Errorf("invalid or duplicate loader sector %d", sector)
		}
		seen[sector] = true
	}

	// The exact template hashes above pin both patch layouts. Keep interpretation
	// of their offsets here, separately from allocation and volume I/O.
	le := binary.LittleEndian
	image := file[:loaderDataBytes(len(t.Loader))]
	header := image[loaderPatchOffset : loaderPatchOffset+24]
	if le.Uint32(header[:4]) != loaderMagic {
		return VolumePatch{}, errors.New("unexpected Syslinux loader patch layout")
	}
	epa := image[int(le.Uint16(header[22:24])):]
	sectors := allocation[1 : len(allocation)-2]
	start := int(le.Uint16(epa[10:12]))
	count := int(le.Uint16(epa[12:14]))
	table := image[start : start+count*10]
	if err := encodeSectorRuns(table, sectors); err != nil {
		return VolumePatch{}, err
	}
	adv := int(le.Uint16(epa[:2]))
	le.PutUint64(image[adv:], allocation[len(allocation)-2])
	le.PutUint64(image[adv+8:], allocation[len(allocation)-1])
	dir := int(le.Uint16(epa[2:4]))
	dirLen := int(le.Uint16(epa[4:6]))
	copy(image[dir:dir+dirLen], loaderBootDirectory+"\x00")
	le.PutUint16(header[8:], uint16(len(allocation)-2))
	le.PutUint16(header[10:], 2)
	le.PutUint32(header[12:], uint32(len(image)/4))
	le.PutUint32(header[16:], 0)
	var sum uint32
	for i := 0; i+4 <= len(image); i += 4 {
		sum += le.Uint32(image[i:])
	}
	le.PutUint32(header[16:], loaderMagic-sum)

	sector := current
	copy(sector[:11], t.BootSector[:11])
	copy(sector[90:510], t.BootSector[90:510])
	le.PutUint32(sector[le.Uint16(epa[14:16]):], uint32(allocation[0]))
	le.PutUint32(sector[le.Uint16(epa[16:18]):], uint32(allocation[0]>>32))
	return VolumePatch{Loader: file, BootSector: sector}, nil
}

func loaderDataBytes(n int) int {
	return (n + bootSectorBytes - 1) / bootSectorBytes * bootSectorBytes
}

func encodeSectorRuns(table []byte, sectors []uint64) error {
	clear(table)
	for len(sectors) != 0 {
		if len(table) < 10 {
			return errors.New("loader FAT32 chain is too fragmented for the Syslinux extent table")
		}
		first := sectors[0]
		run := 1
		for run < len(sectors) && run < maximumExtentSectors && sectors[run] == first+uint64(run) {
			run++
		}
		binary.LittleEndian.PutUint64(table[:8], first)
		binary.LittleEndian.PutUint16(table[8:10], uint16(run))
		sectors, table = sectors[run:], table[10:]
	}
	return nil
}

func expectedArtifact(data []byte, want string) bool {
	got := sha256.Sum256(data)
	return hex.EncodeToString(got[:]) == want
}

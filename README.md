# syslinux-go

Image-based groundwork for a Go Syslinux BIOS installer. The Go API and CLI
work with regular raw image files on Linux and Windows. **This revision does
not install Syslinux, boot an image, or operate on physical disks.** It does
not ship any upstream source or bootloader binaries.

```sh
go test ./...
go run ./cmd/syslinux-go inspect -partition 1 before.img
go run ./cmd/syslinux-go compare -partition 1 before.img after.img
go run ./cmd/syslinux-go map-file -partition 1 after.img syslinux/ldlinux.sys
```

`InspectImage` validates the MBR and the selected primary FAT32 partition's
header geometry. Images must use 512-byte logical sectors. `ImageTarget` is a
public struct which also accepts an optional expected FAT32 volume serial.

`CompareImages` takes two distinct, static images of equal size and selected
partition geometry. It reports changes to the MBR, the selected partition's
active flag, the rest of the partition table, and the number of changed sectors
inside and outside the partition. It does not interpret all FAT contents or
prove that a particular image boots.

`MapImageFile` follows the FAT32 allocation chain for a volume-relative 8.3
path and reports sector runs in **file order**, including fragmented files.
Offsets are volume-relative, not absolute image LBAs. It rejects invalid,
cyclic, or truncated chains. This is useful for identifying the sectors of
`ldlinux.sys` after a reference installer has created it; the command does not
create or patch that file.

The first use case is comparing disposable copies before and after a reference
install. A future installer should be scoped to image files and validated
against identified reference artifacts and actual BIOS boot tests before any
physical-device support is considered.

## Bootloader assets

The Go library is tooling, not the bootloader producer. An installer would
consume the unpatched `ldlinux.sys` and its matching Syslinux boot-sector
and runtime artifacts as a versioned bundle. The installed `ldlinux.sys`
is specific to the target allocation; do not treat it as a drop-in copy of
the template. This repository does not bundle assets or choose an upstream
version on behalf of a consumer.

## Calculate a FAT32 BIOS patch

`InitialLoader` returns the file to allocate at `syslinux/ldlinux.sys`.
`PatchFAT32` takes the original volume boot sector and the allocation of that
file, and returns the replacement loader and sector bytes in memory. Both
functions accept only the original Syslinux 6.03 BIOS templates. The caller
owns all writes, must keep and verify the loader's allocation, and must not
replace MBR data through this API. The output is not a standalone installer.

The optional reference test uses a regular FAT32 image prepared with the
upstream 6.03 mtools installer. Set `SYSLINUX_GO_TEST_ASSETS` to the directory
of the upstream BIOS `ldlinux.sys` and `ldlinux.bss`, and
`SYSLINUX_GO_REFERENCE` to a directory containing `ref.img` (the installed
volume within a raw MBR image), `before-bpb.bin` (its previous volume boot
sector), `ref-bpb.bin` (its installed volume boot sector), and
`ref-loader.sys` (its installed loader). The test compares both byte outputs
and separately checks handling of fragmented allocation.

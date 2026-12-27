# syslinux-go

Image-based groundwork for a Go Syslinux BIOS installer. The Go API and CLI
work with regular raw image files on Linux and Windows. **This revision is
read-only: it does not install Syslinux, boot an image, or operate on physical
disks.** It does not ship any upstream source or bootloader binaries.

```sh
go test ./...
go run ./cmd/syslinux-go inspect -partition 1 before.img
go run ./cmd/syslinux-go compare -partition 1 before.img after.img
```

`InspectImage` validates the MBR and the selected primary FAT32 partition's
header geometry. Images must use 512-byte logical sectors. `ImageTarget` is a
public struct which also accepts an optional expected FAT32 volume serial.

`CompareImages` takes two distinct, static images of equal size and selected
partition geometry. It reports changes to the MBR, the selected partition's
active flag, the rest of the partition table, and the number of changed sectors
inside and outside the partition. It does not interpret all FAT contents or
prove that a particular image boots.

The first use case is comparing disposable copies before and after a reference
install. A future installer should be scoped to image files and validated
against identified reference artifacts and actual BIOS boot tests before any
physical-device support is considered.

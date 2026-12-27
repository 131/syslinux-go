package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	syslinux "github.com/131/syslinux-go"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: syslinux-go <inspect|compare|map-file> [-partition 1] IMAGE [IMAGE|SHORT_PATH]")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	partition := fs.Int("partition", 1, "primary MBR partition (1–4)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	var result any
	var err error
	switch args[0] {
	case "inspect":
		if fs.NArg() != 1 {
			return errors.New("inspect requires one image")
		}
		result, err = syslinux.InspectImage(ctx, syslinux.ImageTarget{Path: fs.Arg(0), Partition: *partition})
	case "map-file":
		if fs.NArg() != 2 {
			return errors.New("map-file requires an image and a volume-relative short path")
		}
		result, err = syslinux.MapImageFile(ctx, syslinux.ImageTarget{Path: fs.Arg(0), Partition: *partition}, fs.Arg(1))
	case "compare":
		if fs.NArg() != 2 {
			return errors.New("compare requires before and after images")
		}
		result, err = syslinux.CompareImages(ctx,
			syslinux.ImageTarget{Path: fs.Arg(0), Partition: *partition},
			syslinux.ImageTarget{Path: fs.Arg(1), Partition: *partition})
	default:
		return fmt.Errorf("unknown command %q; expected inspect, compare, or map-file", args[0])
	}
	if err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(result)
}

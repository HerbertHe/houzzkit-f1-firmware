package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

func run(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: htool-archive inspect|verify FILE, or htool-archive receive DESTINATION")
	}
	if args[0] == "receive" {
		dest := args[1]
		stage, err := os.CreateTemp(filepath.Dir(dest), ".htool-receiving-")
		if err != nil {
			return err
		}
		defer os.Remove(stage.Name())
		_, copyErr := io.Copy(stage, os.Stdin)
		if err := errors.Join(copyErr, stage.Sync(), stage.Close()); err != nil {
			return err
		}
		if err := inspect(stage.Name(), true); err != nil {
			return err
		}
		if err := os.Link(stage.Name(), dest); err == nil || errors.Is(err, os.ErrExist) {
			return err
		}
		// FAT and exFAT cannot hard-link. Reserve the destination before renaming.
		reserved, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err := reserved.Close(); err != nil {
			_ = os.Remove(dest)
			return err
		}
		if err := os.Rename(stage.Name(), dest); err != nil {
			_ = os.Remove(dest)
			return err
		}
		return nil
	}
	switch args[0] {
	case "inspect", "verify":
		return inspect(args[1], args[0] == "inspect")
	default:
		return errors.New("unknown archive operation")
	}
}

func inspect(name string, emit bool) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	report, err := portable.Read(f, nil)
	if err != nil {
		return err
	}
	if emit {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	if !report.Complete {
		_, _ = fmt.Fprintln(os.Stdout, "归档可读取，部分条目缺失。使用 inspect 查看。")
	} else {
		_, _ = fmt.Fprintln(os.Stdout, "归档完整性校验通过。")
	}
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const sharedIdentityRoot = "/userdata/.houzzkit-identity"
const userdataHome = "/userdata/home"

func accountHome(name string) string {
	base := "/home"
	if _, err := os.Stat("/etc/systemd/system/htool-account.service.d/50-userdata-identity.conf"); err == nil {
		base = userdataHome
	}
	return filepath.Join(base, name)
}

func prepareUserdataIdentity() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mounts, err := readResetMounts(ctx)
	if err != nil {
		return err
	}
	root, data, err := resetFilesystem(mounts)
	if err != nil || data.Target != "/userdata" || data.Source == root.Source {
		return errors.New("identity storage requires the separate local eMMC userdata filesystem")
	}
	web, err := user.Lookup("htool")
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(web.Uid)
	if err != nil || uid <= 0 {
		return errors.New("invalid workbench identity UID")
	}
	gid, err := strconv.Atoi(web.Gid)
	if err != nil || gid <= 0 {
		return errors.New("invalid workbench identity GID")
	}
	for _, entry := range []struct {
		name     string
		uid, gid int
		mode     os.FileMode
	}{
		{userdataHome, 0, 0, 0755},
		{"/userdata/docker", 0, 0, 0711},
		{"/userdata/containerd", 0, 0, 0711},
		{sharedIdentityRoot, 0, 0, 0711},
		{sharedIdentityRoot + "/accounts", 0, 0, 0700},
		{sharedIdentityRoot + "/web", uid, gid, 0700},
		{sharedIdentityRoot + "/ssh", 0, 0, 0700},
		{sharedIdentityRoot + "/ssh/etc", 0, 0, 0700},
		{sharedIdentityRoot + "/ssh/etc/ssh", 0, 0, 0700},
	} {
		info, err := os.Lstat(entry.name)
		if errors.Is(err, os.ErrNotExist) {
			if err := createIdentityDir(entry.name, entry.uid, entry.gid, entry.mode); err != nil {
				return err
			}
			info, err = os.Lstat(entry.name)
		}
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() || int(st.Uid) != entry.uid || int(st.Gid) != entry.gid || info.Mode().Perm() != entry.mode {
			return fmt.Errorf("invalid owner or mode for persistent identity directory %s", entry.name)
		}
	}
	return checkSharedMachineID()
}

func checkSharedMachineID() error {
	current, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return err
	}
	id := strings.TrimSpace(string(current))
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" || id == strings.Repeat("0", 32) {
		return errors.New("system machine ID unavailable")
	}
	path := sharedIdentityRoot + "/accounts/machine-id"
	previous, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return atomicWrite(path, []byte(id+"\n"))
	}
	if err != nil {
		return err
	}
	if string(previous) != id+"\n" {
		return errors.New("machine ID differs from the provisioned userdata identity")
	}
	return nil
}

func createIdentityDir(path string, uid, gid int, mode os.FileMode) error {
	parent := filepath.Dir(path)
	staged, err := os.MkdirTemp(parent, ".houzzkit-dir-")
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	if err := os.Chown(staged, uid, gid); err != nil {
		return err
	}
	if err := os.Chmod(staged, mode); err != nil {
		return err
	}
	if err := syncDirectory(staged); err != nil {
		return err
	}
	if err := os.Rename(staged, path); err != nil {
		return err
	}
	return syncDirectory(parent)
}

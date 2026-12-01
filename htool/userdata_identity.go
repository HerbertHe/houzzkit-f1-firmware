package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const sharedIdentityRoot = "/userdata/.houzzkit-identity"
const userdataLogs = "/userdata/.houzzkit-logs"
const userdataHome = "/userdata/home"

const userdataApps = "/userdata/houzzkit"
const userdataZigbee = userdataApps + "/zigbee"
const userdataHardware = userdataZigbee + "/config"
const userdataSrv = userdataApps + "/srv"
const userdataPanel = userdataApps + "/1panel"

func usesUserdataProfile() bool {
	_, err := os.Stat("/etc/systemd/system/htool-account.service.d/50-userdata-identity.conf")
	return err == nil
}

func accountHome(name string) string {
	if usesUserdataProfile() {
		return filepath.Join(userdataHome, name)
	}
	return filepath.Join("/home", name)
}

func hardwareConfigDir() string {
	if usesUserdataProfile() {
		return userdataHardware
	}
	return "/etc/htoold"
}

func hostDataPath(path string) string {
	if !usesUserdataProfile() {
		return path
	}
	if path == "/srv" {
		return userdataSrv
	}
	if path == "/opt/1panel" || strings.HasPrefix(path, "/opt/1panel/") {
		return userdataPanel + strings.TrimPrefix(path, "/opt/1panel")
	}
	return path
}

func prepareUserdataIdentity() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mounts, err := readResetMounts(ctx)
	if err != nil {
		return err
	}
	root, data, err := resetFilesystem(mounts)
	if err != nil || data.Target != "/userdata" || data.Source == root.Source && !sharedDirectoryData(root, data) {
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
	if err := checkSharedMachineID(); err != nil {
		return err
	}
	if err := prepareLogDirs(); err != nil {
		log.Printf("userdata log directories: %v", err)
	}
	if err := prepareApplicationDirs(); err != nil {
		log.Printf("userdata application directories: %v", err)
	}
	return nil
}

func prepareLogDirs() error {
	if err := checkApplicationDir(userdataLogs, 0700, true); err != nil {
		return err
	}
	return errors.Join(
		checkApplicationDir(userdataLogs+"/hardware", 0700, true),
		checkApplicationDir(userdataLogs+"/maintenance", 0700, true),
	)
}

func prepareApplicationDirs() error {
	if err := checkApplicationDir(userdataApps, 0755, true); err != nil {
		return err
	}
	var failures []error
	for _, path := range []string{userdataSrv, userdataPanel} {
		failures = append(failures, checkApplicationDir(path, 0755, false))
	}
	if err := checkApplicationDir(userdataZigbee, 0700, true); err != nil {
		failures = append(failures, err)
	} else {
		failures = append(failures, checkApplicationDir(userdataHardware, 0700, true))
	}
	return errors.Join(failures...)
}

func checkPanelUserdata() error {
	if err := checkApplicationDir(userdataApps, 0755, true); err != nil {
		return err
	}
	info, err := os.Lstat(userdataPanel)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || st.Uid != 0 || info.Mode().Perm()&0700 != 0700 || info.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("invalid owner or mode for %s", userdataPanel)
	}
	return nil
}

func checkApplicationDir(path string, mode os.FileMode, private bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return createIdentityDir(path, 0, 0, mode)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a real directory", path)
	}
	if private {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 || st.Gid != 0 || info.Mode().Perm() != mode {
			return fmt.Errorf("invalid owner or mode for %s", path)
		}
	}
	return nil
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

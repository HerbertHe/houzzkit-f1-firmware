package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type otaAccountCheckpoint struct {
	User       string       `json:"user"`
	RootShadow []string     `json:"root_shadow"`
	Accounts   []otaAccount `json:"accounts"`
}

type otaAccount struct {
	Name        string              `json:"name"`
	Records     map[string][]string `json:"records"`
	Memberships map[string][]string `json:"memberships,omitempty"`
}

type accountDatabase struct {
	name   string
	fields int
}

var otaDatabases = []accountDatabase{{"passwd", 7}, {"shadow", 9}, {"group", 4}, {"gshadow", 4}}

func readAccountDatabase(etc string, db accountDatabase) ([][]string, error) {
	data, err := os.ReadFile(filepath.Join(etc, db.name))
	if err != nil {
		return nil, err
	}
	var records [][]string
	names := make(map[string]bool)
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) != db.fields || fields[0] == "" || names[fields[0]] {
			return nil, fmt.Errorf("invalid or duplicate record in %s", db.name)
		}
		names[fields[0]] = true
		records = append(records, fields)
	}
	return records, nil
}

func accountRecord(records [][]string, name string) []string {
	for _, fields := range records {
		if fields[0] == name {
			return fields
		}
	}
	return nil
}

func captureSetupAccounts(etc, path, username string) error {
	if !usernamePattern.MatchString(username) || reservedNames[username] {
		return errors.New("invalid shared account name")
	}
	databases := make(map[string][][]string, len(otaDatabases))
	for _, db := range otaDatabases {
		entries, err := readAccountDatabase(etc, db)
		if err != nil {
			return err
		}
		databases[db.name] = entries
	}
	state := otaAccountCheckpoint{User: username, RootShadow: accountRecord(databases["shadow"], "root")}
	for _, fields := range databases["passwd"] {
		uid, err := strconv.Atoi(fields[2])
		if err != nil {
			return errors.New("invalid UID in the installed account database")
		}
		if uid < 1000 || uid >= 60000 {
			continue
		}
		name := fields[0]
		account := otaAccount{Name: name, Records: make(map[string][]string), Memberships: make(map[string][]string)}
		for _, db := range otaDatabases {
			entries := databases[db.name]
			account.Records[db.name] = accountRecord(entries, name)
			if db.name != "group" && db.name != "gshadow" {
				continue
			}
			for _, entry := range entries {
				if entry[0] == name {
					continue
				}
				for field := 2; field <= 3; field++ {
					if (db.name == "gshadow" || field == 3) && slices.Contains(strings.Split(entry[field], ","), name) {
						account.Memberships[db.name] = append(account.Memberships[db.name], strconv.Itoa(field)+":"+entry[0])
					}
				}
			}
		}
		state.Accounts = append(state.Accounts, account)
	}
	if err := state.validate(); err != nil {
		return err
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return atomicWrite(path, data)
}

func (state otaAccountCheckpoint) validate() error {
	if !usernamePattern.MatchString(state.User) || reservedNames[state.User] ||
		len(state.RootShadow) != 9 || state.RootShadow[0] != "root" {
		return errors.New("invalid OTA account checkpoint")
	}
	if err := identityRecordSafe(state.RootShadow); err != nil {
		return err
	}
	names, uids, gids := make(map[string]bool), make(map[int]bool), make(map[int]bool)
	for _, account := range state.Accounts {
		if !usernamePattern.MatchString(account.Name) || reservedNames[account.Name] || names[account.Name] {
			return errors.New("invalid or duplicate local account")
		}
		for _, db := range otaDatabases {
			record := account.Records[db.name]
			if len(record) != db.fields || record[0] != account.Name {
				return fmt.Errorf("local account lacks a compatible record in %s", db.name)
			}
			if err := identityRecordSafe(record); err != nil {
				return err
			}
		}
		passwd, group := account.Records["passwd"], account.Records["group"]
		uid, uidErr := strconv.Atoi(passwd[2])
		gid, gidErr := strconv.Atoi(passwd[3])
		if uidErr != nil || gidErr != nil || uid < 1000 || uid >= 60000 || gid < 1000 || gid >= 60000 ||
			group[2] != passwd[3] || passwd[5] != filepath.Join(userdataHome, account.Name) || uids[uid] || gids[gid] {
			return errors.New("local account has a conflicting ID, group or unmanaged home directory")
		}
		names[account.Name], uids[uid], gids[gid] = true, true, true
	}
	if !names[state.User] {
		return errors.New("initialized user is missing from the OTA account checkpoint")
	}
	return nil
}

func identityRecordSafe(record []string) error {
	for _, value := range record {
		if strings.ContainsAny(value, ":\r\n\x00") {
			return errors.New("invalid characters in OTA account checkpoint")
		}
	}
	return nil
}

func mergeOTAAccounts(etc string, state otaAccountCheckpoint) (map[string][]byte, error) {
	if err := state.validate(); err != nil {
		return nil, err
	}
	result := make(map[string][]byte)
	for _, db := range otaDatabases {
		entries, err := readAccountDatabase(etc, db)
		if err != nil {
			return nil, err
		}
		for _, account := range state.Accounts {
			saved := account.Records[db.name]
			if db.name == "passwd" || db.name == "group" {
				id, _ := strconv.Atoi(saved[2])
				for _, row := range entries {
					existingID, err := strconv.Atoi(row[2])
					if err != nil || row[0] != account.Name && id == existingID {
						return nil, fmt.Errorf("OTA account numeric ID collides or is invalid in %s", db.name)
					}
				}
			}
			existing := accountRecord(entries, account.Name)
			switch {
			case existing == nil:
				entries = append(entries, saved)
			case !slices.Equal(existing, saved):
				return nil, fmt.Errorf("OTA account name collides in %s", db.name)
			}
		}
		if db.name == "shadow" {
			root := accountRecord(entries, "root")
			if root == nil {
				return nil, errors.New("target root account is missing")
			}
			copy(root, state.RootShadow)
		}
		for _, account := range state.Accounts {
			for _, binding := range account.Memberships[db.name] {
				fieldText, group, ok := strings.Cut(binding, ":")
				field, err := strconv.Atoi(fieldText)
				if !ok || err != nil || (db.name != "group" && db.name != "gshadow") ||
					(field != 3 && !(db.name == "gshadow" && field == 2)) {
					return nil, errors.New("invalid saved account membership")
				}
				record := accountRecord(entries, group)
				if record == nil {
					return nil, errors.New("required supplementary group is missing in target")
				}
				members := strings.Split(record[field], ",")
				if record[field] == "" {
					record[field] = account.Name
				} else if !slices.Contains(members, account.Name) {
					record[field] += "," + account.Name
				}
			}
		}
		var out strings.Builder
		for _, row := range entries {
			out.WriteString(strings.Join(row, ":"))
			out.WriteByte('\n')
		}
		result[db.name] = []byte(out.String())
	}
	return result, nil
}

func replaceIdentityFile(path string, data []byte) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("unsafe target metadata for %s", filepath.Base(path))
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".ota-identity-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	chownErr := file.Chown(int(owner.Uid), int(owner.Gid))
	chmodErr := file.Chmod(info.Mode().Perm())
	if err := errors.Join(writeErr, chownErr, chmodErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func restoreSetupAccounts(etc, checkpoint string, machineID []byte, username string) error {
	raw, err := os.ReadFile(checkpoint)
	if err != nil {
		return err
	}
	var state otaAccountCheckpoint
	if err := json.Unmarshal(raw, &state); err != nil || state.User != username {
		return errors.New("OTA checkpoint does not match initialized user")
	}
	merged, err := mergeOTAAccounts(etc, state)
	if err != nil {
		return err
	}
	current, err := os.ReadFile(filepath.Join(etc, "machine-id"))
	if err != nil {
		return err
	}
	if len(current) != 0 && string(current) != string(machineID) {
		return errors.New("target already has a different machine ID")
	}
	for _, db := range otaDatabases {
		if err := replaceIdentityFile(filepath.Join(etc, db.name), merged[db.name]); err != nil {
			return err
		}
	}
	if err := replaceIdentityFile(filepath.Join(etc, "machine-id"), machineID); err != nil {
		return err
	}
	fresh := filepath.Join(etc, "htool", "uninitialized")
	if err := os.Remove(fresh); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(filepath.Dir(fresh))
}

const offlineOTARoot = "/run/houzzkit-ota/rootfs"

func offlineOTAIdentity(restore bool) error {
	if os.Geteuid() != 0 {
		return errors.New("offline OTA identity requires root")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mounts, err := readResetMounts(ctx)
	if err != nil {
		return err
	}
	current := coveringMount("/", mounts)
	target := coveringMount(offlineOTARoot, mounts)
	shared := coveringMount("/userdata", mounts)
	disk := emmcDevice(shared)
	if current.Fstype != "rootfs" && current.Fstype != "ramfs" && current.Fstype != "tmpfs" {
		return errors.New("OTA identity may only run from an independent Recovery")
	}
	if disk == "" || shared.Target != "/userdata" || target.Target != offlineOTARoot ||
		emmcDevice(target) != disk || shared.Source == target.Source {
		return errors.New("offline root and userdata must be separate partitions of the same eMMC")
	}
	label, err := exec.CommandContext(ctx, "/usr/bin/lsblk", "-dn", "-o", "PARTLABEL", target.Source).Output()
	if err != nil || strings.TrimSpace(string(label)) != "rootfs" {
		return errors.New("offline identity target is not the eMMC rootfs partition")
	}
	var mount syscall.Statfs_t
	if err := syscall.Statfs(offlineOTARoot, &mount); err != nil {
		return err
	}
	readOnly := mount.Flags&1 != 0
	if restore == readOnly {
		return errors.New("offline root must be read-only for capture and writable for restore")
	}
	accountDir := filepath.Join(sharedIdentityRoot, "accounts")
	for _, dir := range []string{sharedIdentityRoot, accountDir} {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 || !info.IsDir() || info.Mode().Perm()&0022 != 0 ||
			(dir == accountDir && info.Mode().Perm() != 0700) {
			return errors.New("unsafe persistent identity directory")
		}
	}
	etc := filepath.Join(offlineOTARoot, "etc")
	real, err := filepath.EvalSymlinks(etc)
	if err != nil || real != etc {
		return errors.New("unsafe offline etc directory")
	}
	for _, db := range otaDatabases {
		if err := trustedIdentityRecord(filepath.Join(etc, db.name), false); err != nil {
			return err
		}
	}
	idPath := filepath.Join(accountDir, "machine-id")
	guardPath := filepath.Join(accountDir, "initialized.json")
	checkpoint := filepath.Join(accountDir, "accounts.json")
	for _, path := range []string{idPath, guardPath, checkpoint} {
		if err := trustedIdentityRecord(path, true); err != nil {
			return err
		}
	}
	entry, err := readJournal(guardPath)
	if err != nil || !entry.Complete {
		return errors.New("OTA requires an initialized persistent account")
	}
	id, err := os.ReadFile(idPath)
	if err != nil || !validMachineID(id) {
		return errors.New("invalid persistent machine ID")
	}
	if restore {
		htoolDir := filepath.Join(etc, "htool")
		info, err := os.Lstat(htoolDir)
		if err != nil || !info.IsDir() {
			return errors.New("missing or redirected target setup directory")
		}
	}
	offlineIDPath := filepath.Join(etc, "machine-id")
	if err := trustedIdentityRecord(offlineIDPath, false); err != nil {
		return err
	}
	if restore {
		return restoreSetupAccounts(etc, checkpoint, id, entry.Username)
	}
	offlineID, err := os.ReadFile(offlineIDPath)
	if err != nil || string(offlineID) != string(id) {
		return errors.New("installed system and userdata identity differ")
	}
	return captureSetupAccounts(etc, checkpoint, entry.Username)
}

func trustedIdentityRecord(path string, private bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	// Password databases can grow above the checkpoint limit.
	if !ok || st.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 ||
		(private && (info.Mode().Perm()&0077 != 0 || info.Size() > 64<<10)) {
		return fmt.Errorf("unsafe identity record %s", filepath.Base(path))
	}
	return nil
}

func validMachineID(data []byte) bool {
	return len(data) == 33 && data[32] == '\n' &&
		strings.Trim(string(data[:32]), "0123456789abcdef") == "" && string(data[:32]) != strings.Repeat("0", 32)
}

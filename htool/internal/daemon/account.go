package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

type setupRequest struct {
	Username     string `json:"username"`
	Password     string `json:"password"`
	RootPassword string `json:"rootPassword"`
}

type result struct {
	State    string `json:"state"`
	Username string `json:"username,omitempty"`
	Code     int    `json:"code,omitempty"`
	Error    string `json:"error,omitempty"`
}

type journal struct {
	Username string `json:"username"`
	Marker   string `json:"marker"`
	Complete bool   `json:"complete"`
}

type accounts interface {
	comment(string) (string, bool, error)
	nameAvailable(string) (bool, error)
	create(string, string) error
	password(string, string) error
}

type setup struct {
	mu                   sync.Mutex
	accounts             accounts
	statePath, guardPath string
	freshPath, resetPath string
	checkpointPath       string
	loginLimiter         loginLimiter
}

var usernamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{2,31}$`)
var reservedNames = map[string]bool{"root": true, "htool": true, mcpAccount: true, "admin": true, "administrator": true, "sudo": true, "docker": true}

func validPassword(password string) bool {
	if len(password) < 12 || len(password) > 72 {
		return false
	}
	for i := 0; i < len(password); i++ {
		if password[i] < 33 || password[i] > 126 {
			return false
		}
	}
	return true
}

func (r setupRequest) valid() bool {
	return usernamePattern.MatchString(r.Username) && !reservedNames[r.Username] &&
		validPassword(r.Password) && validPassword(r.RootPassword) && r.Password != r.RootPassword
}

func readJournal(path string) (journal, error) {
	var entry journal
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return entry, nil
	}
	if err != nil {
		return entry, err
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return entry, errors.New("invalid setup journal file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return entry, err
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		return journal{}, err
	}
	marker, err := hex.DecodeString(strings.TrimPrefix(entry.Marker, "htool-"))
	if !usernamePattern.MatchString(entry.Username) || reservedNames[entry.Username] ||
		!strings.HasPrefix(entry.Marker, "htool-") || err != nil || len(marker) != 16 {
		return journal{}, errors.New("invalid setup journal contents")
	}
	return entry, nil
}

func atomicWrite(path string, data []byte) error {
	return atomicWriteMode(path, data, 0600)
}

func atomicWriteMode(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".htool-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	modeErr := file.Chmod(mode)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, modeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func syncDirectory(dir string) error {
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func saveJournal(path string, entry journal) error {
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return atomicWrite(path, data)
}

func (s *setup) readState() (journal, error) {
	if resetPending(s.resetPath) {
		return journal{}, errors.New("factory reset is in progress")
	}
	guard, err := readJournal(s.guardPath)
	if err != nil {
		return journal{}, err
	}
	if guard.Username != "" {
		if !guard.Complete {
			return journal{}, errors.New("invalid completion marker")
		}
		return guard, nil
	}
	entry, err := readJournal(s.statePath)
	if err != nil || entry.Username != "" {
		return entry, err
	}
	const marker = "uninitialized\n"
	info, err := os.Lstat(s.freshPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(marker)) {
		return journal{}, errors.New("missing or invalid provisioning state")
	}
	fresh, err := os.ReadFile(s.freshPath)
	if err != nil || string(fresh) != marker {
		return journal{}, errors.New("missing or invalid provisioning state")
	}
	return journal{}, nil
}

func unavailable() result {
	return result{Code: 503, Error: "无法读取设备状态或完成操作。请稍后重试，或通过 SSH 或本机终端检查。"}
}

func setupFailure(stage, message string, err error) result {
	log.Printf("first-boot setup: stage=%s: %v", stage, err)
	var pathErr *os.PathError
	switch {
	case errors.As(err, &pathErr) && filepath.IsAbs(pathErr.Path):
		logAccountStorage(stage, filepath.Dir(pathErr.Path))
	case stage == "create_user_failed":
		logAccountStorage(stage, "/etc")
		logAccountStorage(stage, "/home")
	case stage == "set_user_password_failed" || stage == "set_root_password_failed":
		logAccountStorage(stage, "/etc")
	}
	return result{Code: 503, Error: message + "（" + stage + "）"}
}

func logAccountStorage(stage, path string) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		log.Printf("first-boot setup: stage=%s path=%q statfs=%v", stage, path, err)
		return
	}
	log.Printf("first-boot setup: stage=%s path=%q available_bytes=%d available_inodes=%d",
		stage, path, uint64(fs.Bavail)*uint64(fs.Bsize), fs.Ffree)
}

func describeState(entry journal) result {
	if entry.Complete {
		return result{State: "complete", Username: entry.Username}
	}
	if entry.Username != "" {
		return result{State: "pending", Username: entry.Username}
	}
	return result{State: "ready"}
}

func (s *setup) status() result {
	if !s.mu.TryLock() {
		return result{State: "running"}
	}
	defer s.mu.Unlock()
	entry, err := s.readState()
	if err != nil {
		return setupFailure("read_setup_state", "无法读取首启状态", err)
	}
	return describeState(entry)
}

func (s *setup) apply(request setupRequest) result {
	if !request.valid() {
		return result{Code: 400, Error: "请检查用户名和两组密码的规则。"}
	}
	if !s.mu.TryLock() {
		return result{Code: 409, Error: "设备正在处理另一项设置。"}
	}
	defer s.mu.Unlock()

	entry, err := s.readState()
	if err != nil {
		return setupFailure("read_setup_state", "无法读取首启状态", err)
	}
	if entry.Complete {
		return result{State: "complete", Username: entry.Username, Code: 409, Error: "设备已完成设置。"}
	}
	if entry.Username != "" && entry.Username != request.Username {
		return result{State: "pending", Username: entry.Username, Code: 409, Error: "请使用原用户名恢复未完成的设置。"}
	}
	comment, exists, err := s.accounts.comment(request.Username)
	if err != nil {
		return setupFailure("lookup_user", "无法检查现有用户", err)
	}
	if exists && (entry.Marker == "" || comment != entry.Marker) {
		return result{Code: 409, Error: "此用户名已存在。"}
	}
	if entry.Username == "" {
		available, err := s.accounts.nameAvailable(request.Username)
		if err != nil {
			return setupFailure("check_user_availability", "无法检查用户组或主目录", err)
		}
		if !available {
			return result{Code: 409, Error: "此用户名与已有用户组或主目录冲突。"}
		}
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return setupFailure("generate_setup_marker", "无法生成首启标记", err)
		}
		entry = journal{Username: request.Username, Marker: "htool-" + hex.EncodeToString(nonce[:])}
		if err := saveJournal(s.statePath, entry); err != nil {
			return setupFailure("write_pending_state", "无法保存首启进度", err)
		}
	}
	// A durable pending journal now owns setup. Removing the image marker prevents
	// reopening registration if the completed account records are later lost.
	if err := os.Remove(s.freshPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return setupFailure("remove_fresh_marker", "无法移除首次开机标记", err)
	}
	if err := syncDirectory(filepath.Dir(s.freshPath)); err != nil {
		return setupFailure("sync_fresh_marker_directory", "无法同步首次开机标记目录", err)
	}
	if !exists {
		if err := s.accounts.create(entry.Username, entry.Marker); err != nil {
			return setupFailure("create_user_failed", "无法创建普通用户", err)
		}
	}
	if err := s.accounts.password(entry.Username, request.Password); err != nil {
		return setupFailure("set_user_password_failed", "无法设置普通用户密码", err)
	}
	if err := s.accounts.password("root", request.RootPassword); err != nil {
		return setupFailure("set_root_password_failed", "无法设置管理员密码", err)
	}
	if s.checkpointPath != "" {
		if err := captureSetupAccounts("/etc", s.checkpointPath, entry.Username); err != nil {
			return setupFailure("checkpoint_account_failed", "无法保存共享账号状态", err)
		}
	}
	entry.Complete = true
	if err := saveJournal(s.guardPath, entry); err != nil {
		return setupFailure("write_completion_marker_failed", "无法保存首启完成标记", err)
	}
	// The independent completion marker is authoritative if this second write fails.
	_ = saveJournal(s.statePath, entry)
	return describeState(entry)
}

func (s *setup) authenticate(password string) result {
	if s.status().State != "complete" {
		return unavailable()
	}
	if !s.loginLimiter.attempt() {
		return result{Code: 429, Error: "登录过于频繁，请稍后重试。"}
	}
	defer s.loginLimiter.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/local/libexec/htoold-pam")
	cmd.Stdin = strings.NewReader(password)
	err := cmd.Run()
	if err == nil {
		return result{State: "authenticated"}
	}
	var status *exec.ExitError
	if errors.As(err, &status) && status.ExitCode() == 1 {
		return result{Code: 401, Error: "管理员密码错误或账号当前不可登录。"}
	}
	return unavailable()
}

type systemAccounts struct{}

func (systemAccounts) comment(name string) (string, bool, error) {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return "", false, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) == 7 && fields[0] == name {
			return fields[4], true, nil
		}
	}
	return "", false, nil
}

func (systemAccounts) nameAvailable(name string) (bool, error) {
	if _, err := user.LookupGroup(name); err == nil {
		return false, nil
	} else {
		var unknown user.UnknownGroupError
		if !errors.As(err, &unknown) {
			return false, err
		}
	}
	if _, err := os.Lstat(accountHome(name)); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, nil
}

func (systemAccounts) create(name, marker string) error {
	cmd := exec.Command("/usr/sbin/useradd", "--create-home", "--user-group", "--key", "HOME_MODE=0750", "--shell", "/bin/bash",
		"--home-dir", accountHome(name), "--comment", marker, "--", name)
	return runAccountCommand(cmd, "")
}

func (systemAccounts) password(name, value string) error {
	cmd := exec.Command("/usr/sbin/chpasswd")
	cmd.Stdin = strings.NewReader(name + ":" + value + "\n")
	return runAccountCommand(cmd, value)
}

// Keep command diagnostics in the service log and leave the public setup error generic.
func runAccountCommand(cmd *exec.Cmd, password string) error {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		diagnostic := stderr.String()
		if password != "" {
			diagnostic = strings.ReplaceAll(diagnostic, password, "[redacted]")
		}
		if diagnostic = strings.TrimSpace(diagnostic); diagnostic != "" {
			return fmt.Errorf("%s: %w: %q", filepath.Base(cmd.Path), err, diagnostic)
		}
		return fmt.Errorf("%s: %w", filepath.Base(cmd.Path), err)
	}
	return nil
}

func decodeJSON(reader io.Reader, target any) error {
	return decodeLimitedJSON(reader, target, 4096)
}

func decodeLimitedJSON(reader io.Reader, target any, limit int64) error {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil || int64(len(data)) > limit {
		return errors.New("invalid request size")
	}
	return decodeStrictJSON(data, target)
}

func decodeStrictJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected trailing input")
	}
	return nil
}

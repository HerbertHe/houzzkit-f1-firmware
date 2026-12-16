//go:build linux

package main

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const recoveryAddress = "192.168.55.1"
const recoveryPageRoot = "/usr/share/houzzkit-recovery"

func serveWebRecovery(disk directoryDisk) error {
	if err := os.MkdirAll(physicalRoot, 0700); err != nil {
		return err
	}
	if err := syscall.Mount(diskNode(disk.root), physicalRoot, "ext4", syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
		return err
	}
	defer syscall.Unmount(physicalRoot, 0)
	if err := syscall.Mount(filepath.Join(physicalRoot, "userdata"), userdataPath, "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	defer syscall.Unmount(userdataPath, 0)
	if err := syscall.Mount("", userdataPath, "", syscall.MS_REMOUNT|syscall.MS_BIND|syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
		return err
	}
	if err := protectedUserdata(); err != nil {
		return err
	}

	iface, err := recoveryEthernet()
	if err != nil {
		return err
	}
	dhcp, err := openRecoveryDHCP(iface)
	if err != nil {
		return err
	}
	defer dhcp.Close()
	go serveRecoveryDHCP(dhcp)
	listener, err := listenRecovery(iface, recoveryAddress+":80")
	if err != nil {
		return err
	}
	defer listener.Close()
	var busy atomic.Bool
	var status atomic.Value
	status.Store("等待上传")
	mux := http.NewServeMux()
	for url, asset := range map[string]string{"/{$}": "index.html", "/style.css": "style.css", "/icons.svg": "icons.svg", "/recovery.js": "recovery.js"} {
		mux.HandleFunc("GET "+url, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFile(w, r, filepath.Join(recoveryPageRoot, asset))
		})
	}
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, status.Load())
	})
	mux.HandleFunc("POST /repair", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "http://"+recoveryAddress || r.Header.Get("X-Houzzkit-Recovery") != "repair" {
			http.Error(w, "无效的恢复请求", http.StatusForbidden)
			return
		}
		if !busy.CompareAndSwap(false, true) {
			http.Error(w, "正在处理另一个恢复任务", http.StatusConflict)
			return
		}
		status.Store("正在接收恢复包")
		r.Body = http.MaxBytesReader(w, r.Body, 64<<30)
		next, err := recoveryUpload(r)
		if err == nil {
			err = repairFromUpload(disk, next, func(phase string) { status.Store(phase) })
		}
		if err != nil {
			status.Store("恢复失败")
			busy.Store(false)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		status.Store("正在重启")
		fmt.Fprintln(w, "恢复包已部署，设备即将重启。恢复完成后，请重新安装此前自行安装的程序，并沿用原数据路径。")
		go func() {
			time.Sleep(2 * time.Second)
			syscall.Sync()
			if err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART); err != nil {
				status.Store("请手动重启设备")
			}
		}()
	})
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Hour, IdleTimeout: 15 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if r.Host != recoveryAddress {
				http.Error(w, "请使用直连恢复地址", http.StatusForbidden)
				return
			}
			mux.ServeHTTP(w, r)
		})}
	return server.Serve(listener)
}

type recoveryNextFile func() (string, io.Reader, error)

func recoveryUpload(r *http.Request) (recoveryNextFile, error) {
	if r.Header.Get("Content-Type") == "application/x-tar" {
		reader := tar.NewReader(r.Body)
		return func() (string, io.Reader, error) {
			header, err := reader.Next()
			if err != nil {
				return "", nil, err
			}
			if header.Typeflag != tar.TypeReg || filepath.Base(header.Name) != header.Name {
				return "", nil, errors.New("恢复包包含非法路径或文件类型")
			}
			return header.Name, reader, nil
		}, nil
	}
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	return func() (string, io.Reader, error) {
		part, err := reader.NextPart()
		if err != nil {
			return "", nil, err
		}
		return part.FileName(), part, nil
	}, nil
}

func repairFromUpload(disk directoryDisk, next recoveryNextFile, status func(string)) (result error) {
	if err := os.Mkdir(sharedControlDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := privateRootDirectory(sharedControlDir); err != nil {
		return err
	}
	f, err := openOTABlock(diskNode(disk.control))
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := otarecovery.ReadBootControl(f)
	if err != nil || (current.Phase != otarecovery.BootConfirmed && current.Phase != otarecovery.BootRestored) ||
		current.Generation > math.MaxUint32-9 ||
		current.ConfirmedSequence == math.MaxUint64 {
		return errors.New("启动控制记录尚未处于可恢复状态")
	}
	oldRoot := deploymentPath(physicalRoot, current.ConfirmedSequence)
	for _, name := range []string{"factory-reset.json", "restore-transaction.json"} {
		if _, err := os.Lstat(filepath.Join(oldRoot, maintenanceStatePath, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("存在待处理的恢复出厂或数据还原任务")
		}
	}
	var installed fwcheck.Metadata
	if err := readTrustedJSON(filepath.Join(oldRoot, firmwareMetadata), false, &installed); err != nil {
		return err
	}
	if err := checkDirectoryDeployment(oldRoot, installed, current.ConfirmedSequence); err != nil {
		return err
	}
	name, part, err := next()
	if err != nil || name != manifestName {
		return errors.New("恢复包必须先提供 manifest.json")
	}
	raw, err := io.ReadAll(io.LimitReader(part, otabundle.MaxManifest+1))
	if err != nil {
		return err
	}
	m, err := otabundle.Parse(raw)
	if err != nil {
		return err
	}
	release, err := fwcheck.ReleaseSequence(installed.Version, installed.Flavor)
	if err != nil {
		return err
	}
	requested, err := fwcheck.ReleaseSequence(m.Version, m.Flavor)
	if err != nil || requested != m.ReleaseSequence {
		return errors.New("恢复包版本与发行序号不一致")
	}
	if err := m.CheckRecoveryCompatibility(directoryIdentity(installed, release)); err != nil {
		return err
	}
	current, err = finishRepairTask(disk, f, current, installed)
	if err != nil {
		return err
	}
	id := directoryTargetID(current.ConfirmedSequence, m.ReleaseSequence)
	if err := clearDirectoryStageForID(disk, current.ConfirmedSequence); err != nil {
		return err
	}
	bootFree := uint64(0)
	if err := writableDirectoryBoot(disk, func(path string) error {
		var fs syscall.Statfs_t
		if err := syscall.Statfs(path, &fs); err != nil {
			return err
		}
		bootFree = fs.Bavail * uint64(fs.Bsize)
		return nil
	}); err != nil {
		return err
	}
	checkSpace := func(staged uint64) error {
		var fs syscall.Statfs_t
		if err := syscall.Statfs(userdataPath, &fs); err != nil {
			return err
		}
		_, err := m.PreflightRemaining(otabundle.Capacity{
			BootBytes: bootFree, FreeBytes: fs.Bavail * uint64(fs.Bsize), FreeInodes: fs.Ffree,
			ReserveBytes: otaReserveBytes,
		}, staged)
		return err
	}
	if err := prepareStage(raw, checkSpace); err != nil {
		return err
	}
	defer func() {
		if _, err := os.Lstat(otaTask); result != nil && errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, clearDirectoryStageForID(disk, current.ConfirmedSequence))
		}
	}()
	var staged uint64
	for _, a := range m.Assets {
		name, part, err := next()
		if err != nil || name != a.Name {
			return fmt.Errorf("缺少恢复包文件 %s", a.Name)
		}
		if err := saveAsset(part, stagingPath, a, func(written uint64) error { return checkSpace(staged + min(written, a.Bytes)) }, nil); err != nil {
			return err
		}
		staged += a.Bytes
	}
	if _, _, err := next(); err != io.EOF {
		return errors.New("恢复包包含额外文件")
	}
	if err := checkSpace(staged); err != nil {
		return err
	}
	status("正在校验并解包")
	if err := extractDirectoryCandidate(disk, m, id); err != nil {
		return err
	}
	status("正在恢复受管配置")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/local/bin/htoold", "prepare-directory-ota", strconv.FormatUint(id, 10), strconv.FormatUint(current.ConfirmedSequence, 10))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("无法保留原系统的账号或受管配置: %w", err)
	}
	var candidate fwcheck.Metadata
	if err := readTrustedJSON(filepath.Join(stagedDirectory(physicalRoot, id), firmwareMetadata), false, &candidate); err != nil {
		return err
	}
	status("正在部署")
	return promoteDirectory(disk, f, current, installed, candidate, m.Version, sha256.Sum256(raw), id, nil, nil, nil, nil, nil)
}

// The previous OS may never have reached its normal cleanup service.
func finishRepairTask(disk directoryDisk, f *os.File, current otarecovery.BootRecord, installed fwcheck.Metadata) (otarecovery.BootRecord, error) {
	if _, err := os.Lstat(otaTask); errors.Is(err, os.ErrNotExist) && current.Phase == otarecovery.BootConfirmed {
		return current, nil
	}
	var task deviceTask
	if err := readTrustedJSON(otaTask, true, &task); err != nil {
		return current, err
	}
	obsolete, err := recoveryCleanupID(current, task, installed)
	if err != nil {
		return current, err
	}
	if current.Phase == otarecovery.BootRestored {
		next := otarecovery.BootRecord{Generation: current.Generation + 1, Phase: otarecovery.BootConfirmed,
			ConfirmedSequence: current.ConfirmedSequence}
		if err := otarecovery.CommitBootControl(f, current, next); err != nil {
			return current, err
		}
		current = next
	}
	if task.CleanupDone {
		return current, removePendingTask()
	}
	root := deploymentPath(physicalRoot, current.ConfirmedSequence)
	if err := finishDirectoryCleanup(disk, root, current.ConfirmedSequence, obsolete, true); err != nil {
		return current, err
	}
	return current, removePendingTask()
}

func recoveryCleanupID(current otarecovery.BootRecord, task deviceTask, installed fwcheck.Metadata) (uint64, error) {
	control := task.Control
	if task.Installed.Layout != otabundle.DirectoryLayout || task.Candidate.Layout != otabundle.DirectoryLayout ||
		control.Phase != otarecovery.BootReady || control.Generation < 2 ||
		control.ConfirmedSequence == 0 || control.TrialSequence <= control.ConfirmedSequence ||
		control.ManifestSHA256 == [32]byte{} {
		return 0, errors.New("恢复任务与启动控制记录不一致")
	}
	if current.Phase == otarecovery.BootConfirmed && current.ConfirmedSequence == control.TrialSequence {
		return confirmedRepairCleanupID(current, task, installed)
	}
	if current.ConfirmedSequence != control.ConfirmedSequence || installed != task.Installed {
		return 0, errors.New("当前部署与回滚任务记录不一致")
	}
	switch current.Phase {
	case otarecovery.BootRestored:
		if !task.Completed || current.Generation <= control.Generation || current.TrialSequence != control.TrialSequence ||
			current.ManifestSHA256 != control.ManifestSHA256 {
			return 0, errors.New("无法确认上次试启动的回滚结果")
		}
	case otarecovery.BootConfirmed:
		if !task.Completed {
			// A canceled handoff can leave either the predecessor record or
			// the next confirmed record in place before the task is marked.
			if current.Generation != control.Generation-1 && current.Generation != control.Generation+1 {
				return 0, errors.New("存在未完成的 OTA 事务")
			}
		} else if current.Generation < control.Generation || task.Result == "installed" {
			return 0, errors.New("回滚任务与已确认的启动记录不一致")
		}
	default:
		return 0, errors.New("启动控制记录尚未处于可恢复状态")
	}
	return control.TrialSequence, nil
}

func confirmedRepairCleanupID(current otarecovery.BootRecord, task deviceTask, installed fwcheck.Metadata) (uint64, error) {
	// Ready -> Writing -> Trial -> TrialUsed -> Confirmed advances four generations.
	if current.Phase != otarecovery.BootConfirmed || !task.Completed || task.Result != "installed" ||
		task.Control.Phase != otarecovery.BootReady || task.Control.ConfirmedSequence == 0 ||
		task.Control.TrialSequence <= task.Control.ConfirmedSequence || current.ConfirmedSequence != task.Control.TrialSequence ||
		current.Generation < task.Control.Generation || current.Generation-task.Control.Generation != 4 ||
		task.Control.ManifestSHA256 == [32]byte{} || installed.Version != task.Candidate.Version ||
		installed.SourceCommit != task.Candidate.SourceCommit || installed.Board != task.Candidate.Board ||
		installed.Flavor != task.Candidate.Flavor || installed.Layout != task.Candidate.Layout {
		return 0, errors.New("已确认部署与遗留恢复任务不一致")
	}
	return task.Control.ConfirmedSequence, nil
}

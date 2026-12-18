package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

func recoverRestoreCLI() error {
	return recoverRestoreStartup(true)
}

func recoverRestoreStartup(deferSSD bool) error {
	if os.Geteuid() != 0 {
		return errors.New("root privileges required")
	}
	m, err := newMaintenance(maintenanceDir)
	if err != nil {
		return err
	}
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	defer unlock()
	tx, err := readTransaction(m.restoreJournal())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || deferSSD && hasSSDRestoreChanges(tx) {
		return err
	}
	return recoverRestoreTransaction(m.restoreJournal(), nil)
}

func backupCLI(args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("以管理员身份运行 htoold backup")
	}
	if len(args) < 2 {
		return errors.New("usage: htoold backup inventory|export config|full; plan FILE; restore FILE [--overwrite] ITEM...")
	}
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
	defer stop()
	ctx, cancel := context.WithTimeout(signals, 2*time.Hour)
	defer cancel()
	encode := func(v any) error {
		out := json.NewEncoder(os.Stdout)
		out.SetIndent("", "  ")
		return out.Encode(v)
	}
	m, err := newMaintenance(maintenanceDir)
	if err != nil {
		return err
	}
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if resetPending(filepath.Join(m.dir, resetFile)) {
		return errors.New("factory reset is pending")
	}
	if err := m.recover(); err != nil {
		return err
	}
	if err := resumeApplications(m.dir); err != nil {
		return err
	}
	switch args[0] {
	case "inventory", "export":
		if len(args) != 2 {
			return errors.New("指定 full 或 config 备份范围")
		}
		var snapshot *otarecovery.DockerReferences
		if args[0] == "export" {
			snapshot, err = prepareBackupDocker(ctx, m.dir)
			if err != nil {
				return err
			}
		}
		manifest, sources, err := backupInventory(ctx, args[1])
		if err != nil {
			return err
		}
		if args[0] == "inventory" {
			return encode(manifest)
		}
		_, archiveErr, resumeErr := writeBackup(ctx, m.dir, os.Stdout, manifest, sources, snapshot)
		if resumeErr != nil {
			resumeErr = fmt.Errorf("恢复应用服务失败：%w", resumeErr)
		}
		return errors.Join(archiveErr, resumeErr)
	case "plan", "restore":
		file, err := os.Open(args[1])
		if err != nil {
			return err
		}
		defer file.Close()
		report, err := portable.Read(file, nil)
		if err != nil {
			return err
		}
		if report.Manifest.Kind != "backup" {
			return errors.New("请选择数据备份归档")
		}
		plan := findRestorePlan(ctx, report)
		if args[0] == "plan" {
			return encode(plan)
		}
		id, err := randomID()
		if err != nil {
			return err
		}
		selected := make(map[string]bool)
		overwrite := false
		for _, arg := range args[2:] {
			if arg == "--overwrite" {
				overwrite = true
			} else {
				selected[arg] = true
			}
		}
		job := maintenanceJob{ID: id, Kind: "restore", State: "running"}
		if err := m.save(job); err != nil {
			return err
		}
		job.Paths, err = restoreArchive(ctx, m.dir, &job, file, plan, selected, overwrite, nil)
		if err != nil {
			if job.Paths != nil {
				job.State, job.Detail = "committed-warning", "数据已写入，启动或收尾失败："+scrubLog(err.Error())
			} else {
				job.State, job.Detail = "failed", scrubLog(err.Error())
			}
		} else {
			job.State, job.Detail = "complete", logRestoreResult(job.Paths)
		}
		if saveErr := m.save(job); saveErr != nil {
			return errors.Join(err, saveErr)
		}
		if err != nil {
			return errors.Join(err, encode(job))
		}
		return encode(job)
	default:
		return fmt.Errorf("未知操作 %s。数据状态目录为 %s", args[0], filepath.Clean(m.dir))
	}
}

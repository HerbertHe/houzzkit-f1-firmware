//go:build linux

package daemon

import (
	"encoding/base64"
	"errors"
	"syscall"
)

func readBackupACL(path string) (map[string]string, error) {
	attrs := make(map[string]string)
	for _, name := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
		var data [8192]byte
		n, err := syscall.Getxattr(path, name, data[:])
		if errors.Is(err, syscall.ENODATA) || errors.Is(err, syscall.ENOTSUP) {
			continue
		}
		if err != nil {
			return nil, err
		}
		attrs[name] = base64.StdEncoding.EncodeToString(data[:n])
	}
	if len(attrs) == 0 {
		return nil, nil
	}
	return attrs, nil
}

func applyBackupACL(path string, attrs map[string]string) error {
	for name, value := range attrs {
		data, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return err
		}
		if err := syscall.Setxattr(path, name, data, 0); err != nil {
			return err
		}
	}
	return nil
}

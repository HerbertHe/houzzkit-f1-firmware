//go:build !linux

package daemon

import "errors"

func readBackupACL(string) (map[string]string, error) { return nil, nil }
func applyBackupACL(_ string, attrs map[string]string) error {
	if len(attrs) > 0 {
		return errors.New("ACL restore requires Linux")
	}
	return nil
}

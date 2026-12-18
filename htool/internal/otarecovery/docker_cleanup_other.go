//go:build !linux

package otarecovery

import (
	"context"
	"errors"
	"os"
)

func ReadDockerCleanupSnapshot(context.Context) (DockerReferences, error) {
	return DockerReferences{}, errors.New("Docker cleanup requires Linux")
}

func WithDockerStopped(context.Context, string, DockerReferences, func() error) error {
	return errors.New("Docker cleanup requires Linux")
}

func CheckDockerStartGuard(context.Context) error {
	return errors.New("Docker start guard requires Linux")
}

func WithDockerAndUnitsStopped(context.Context, string, DockerReferences, []string, func() error) error {
	return errors.New("Docker cleanup requires Linux")
}

func LockDockerCleanup(int) (*os.File, error) {
	return nil, errors.New("Docker cleanup requires Linux")
}

func CheckDockerOffline(context.Context) error {
	return errors.New("Docker cleanup requires Linux")
}

func ReadDockerBackupSnapshot(context.Context) (DockerReferences, error) {
	return DockerReferences{}, errors.New("Docker backup requires Linux")
}

//go:build !linux

package otarecovery

import (
	"context"
	"errors"
)

func ReadDockerCleanupSnapshot(context.Context) (DockerReferences, error) {
	return DockerReferences{}, errors.New("Docker cleanup requires Linux")
}

func WithDockerStopped(context.Context, string, DockerReferences, func() error) error {
	return errors.New("Docker cleanup requires Linux")
}

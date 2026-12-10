//go:build !linux

package main

import (
	"context"
	"errors"
)

func applySSDAction(context.Context, string, string) error { return errors.New("需要 Linux") }
func mountConfiguredSSD() error                            { return errors.New("需要 Linux") }

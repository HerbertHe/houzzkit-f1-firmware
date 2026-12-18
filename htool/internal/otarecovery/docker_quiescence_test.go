package otarecovery

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestVerifyDockerStoppedRejectsLateWriters(t *testing.T) {
	for _, tc := range []struct {
		name, docker, socket, containerd, tasks, processes string
		stopSocket, wantOK                                 bool
	}{
		{name: "late Docker start", docker: "activating", socket: "inactive", containerd: "active", stopSocket: true},
		{name: "live socket", docker: "inactive", socket: "active", containerd: "active", stopSocket: true},
		{name: "late container left behind", docker: "inactive", socket: "inactive", containerd: "active", tasks: "new-container", stopSocket: true},
		{name: "stopped daemon and no tasks", docker: "inactive", socket: "inactive", containerd: "active", stopSocket: true, wantOK: true},
		{name: "orphaned shim after containerd stopped", docker: "inactive", socket: "inactive", containerd: "failed", processes: "/usr/bin/containerd-shim-runc-v2", stopSocket: true},
		{name: "missing SSD and failed services", docker: "failed", socket: "inactive", containerd: "failed", wantOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(_ context.Context, path string, args ...string) ([]byte, error) {
				switch {
				case path == "/usr/bin/ps":
					return []byte(tc.processes), nil
				case args[len(args)-1] == "docker.service":
					return []byte(tc.docker), nil
				case args[len(args)-1] == "docker.socket":
					return []byte(tc.socket), nil
				case args[len(args)-1] == "containerd.service":
					return []byte(tc.containerd), nil
				case path == "/usr/bin/ctr" && strings.Join(args, " ") == "namespaces list -q":
					return []byte("moby"), nil
				case path == "/usr/bin/ctr" && strings.Join(args, " ") == "--namespace moby tasks list -q":
					return []byte(tc.tasks), nil
				default:
					return nil, errors.New("unexpected system command")
				}
			}
			if err := verifyDockerStopped(context.Background(), run, tc.stopSocket); (err == nil) != tc.wantOK {
				t.Fatalf("quiescence check = %v, want success %v", err, tc.wantOK)
			}
		})
	}
}

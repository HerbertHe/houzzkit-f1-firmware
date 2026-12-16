package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDockerReferenceDigestDetectsConcurrentConfigurationChanges(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(path, content string) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	digest := func() string {
		t.Helper()
		value, err := dockerReferenceDigest(context.Background(), root, filepath.Join(root, "daemon.json"))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	write("daemon.json", "{}")
	write("volumes/metadata.db", "original metadata")
	write("containers/one/hostconfig.json", "{}")
	config := "containers/one/config.v2.json"
	write(config, "{\"Config\":{},\"MountPoints\":{\"/data\":{\"Source\":\"/userdata/app\",\"ID\":\"mounted\"}},\"State\":{\"Running\":true}}")
	before := digest()
	write(config, "{\"Config\":{},\"MountPoints\":{\"/data\":{\"Source\":\"/userdata/app\"}},\"State\":{\"Running\":false}}")
	if digest() != before {
		t.Fatal("a normal container shutdown changed the reference digest")
	}
	write("containers/two/hostconfig.json", "{\"Binds\":[\"/run/houzzkit/sysroot/deployments/100/app:/data\"]}")
	write("containers/two/config.v2.json", "{\"Config\":{},\"MountPoints\":{}}")
	afterCreate := digest()
	if afterCreate == before {
		t.Fatal("missed a new container added after inventory")
	}
	if err := os.RemoveAll(filepath.Join(root, "containers", "two")); err != nil {
		t.Fatal(err)
	}
	changed := time.Now().Add(time.Second)
	if err := os.Chtimes(filepath.Join(root, "containers"), changed, changed); err != nil {
		t.Fatal(err)
	}
	afterTransient := digest()
	if afterTransient == before {
		t.Fatal("missed a transient container created and removed after inventory")
	}
	write("volumes/app/opts.json", "{\"MountDevice\":\"/run/houzzkit/sysroot/deployments/100/app\"}")
	afterVolume := digest()
	if afterVolume == afterTransient {
		t.Fatal("missed a new local volume configuration")
	}
	write("volumes/metadata.db", "changed metadata")
	if digest() == afterVolume {
		t.Fatal("missed a change to the volume database")
	}
}

func TestVerifyDockerReferencePathsRejectsRetargetedLinks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	safe, changed := filepath.Join(root, "original"), filepath.Join(root, "changed")
	for _, dir := range []string{safe, changed} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "configured")
	if err := os.Symlink(safe, link); err != nil {
		t.Fatal(err)
	}
	proof := map[string]string{link: safe}
	if err := verifyDockerReferencePaths(proof); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(changed, link); err != nil {
		t.Fatal(err)
	}
	if err := verifyDockerReferencePaths(proof); err == nil {
		t.Fatal("accepted a host path that changed after inspection")
	}
}

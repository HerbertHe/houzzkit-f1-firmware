package daemon

import "path/filepath"

// Paths in separate bind mounts share the same device and can be compared
// using their paths from that filesystem's root, including deployment roots.
func backupPathWithin(path, parent string, mounts []resetMount) bool {
	pathMount, parentMount := coveringMount(path, mounts), coveringMount(parent, mounts)
	if pathMount.Device == "" || parentMount.Device == "" ||
		!filepath.IsAbs(pathMount.FSRoot) || !filepath.IsAbs(parentMount.FSRoot) {
		return mountedUnder(path, parent)
	}
	if pathMount.Device != parentMount.Device || pathMount.Fstype != parentMount.Fstype {
		return false
	}
	pathRel, pathErr := filepath.Rel(pathMount.Target, path)
	parentRel, parentErr := filepath.Rel(parentMount.Target, parent)
	return pathErr == nil && parentErr == nil &&
		mountedUnder(filepath.Join(pathMount.FSRoot, pathRel), filepath.Join(parentMount.FSRoot, parentRel))
}

func backupMountOverlaps(bind, source string, mounts []resetMount) bool {
	if mountedUnder(bind, source) || mountedUnder(source, bind) ||
		backupPathWithin(bind, source, mounts) || backupPathWithin(source, bind, mounts) {
		return true
	}
	// A container may bind an ancestor recursively, including another
	// filesystem mounted below that ancestor in the host namespace.
	for _, mount := range mounts {
		if mount.Target != "" && mountedUnder(mount.Target, bind) &&
			(backupPathWithin(source, mount.Target, mounts) || backupPathWithin(mount.Target, source, mounts)) {
			return true
		}
	}
	return false
}

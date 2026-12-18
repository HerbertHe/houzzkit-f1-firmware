package daemon

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

const maxOTAComposeFiles = 128
const maxOTAComposeSize = 512 << 10
const maxOTAProjectDirs = 256

var otaComposeNames = []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml",
	"compose.override.yaml", "compose.override.yml", "docker-compose.override.yml", "docker-compose.override.yaml"}

type otaComposeScan struct {
	ctx                  context.Context
	check                func(name, path string, writable, runtimeFiles bool) bool
	emit                 func(otaDockerData)
	seen                 map[[2]string]bool
	dirs                 int
	projectLimitReported bool
	limited              bool
}

func newOTAComposeScan(ctx context.Context, check func(string, string, bool, bool) bool, emit func(otaDockerData)) *otaComposeScan {
	return &otaComposeScan{ctx: ctx, check: check, emit: emit, seen: map[[2]string]bool{}}
}

func (s *otaComposeScan) review(name, path, detail string) {
	s.emit(otaDockerData{Name: name, Path: path, State: "review", Detail: detail})
}

func (s *otaComposeScan) scanDefaultProjects() {
	s.scanProjectTree("/srv/compose", 1)
	s.scanProjectTree("/opt/1panel/docker/compose", 1)
	s.scanProjectTree("/opt/1panel/apps", 2)
}

func (s *otaComposeScan) scanProjectTree(root string, depth int) {
	if s.ctx.Err() != nil {
		return
	}
	if s.dirs >= maxOTAProjectDirs {
		if !s.projectLimitReported {
			s.projectLimitReported = true
			s.review("受管 Compose 项目", "", "目录数量超过单次扫描范围")
		}
		return
	}
	s.dirs++
	if !composeFileExists(root) || !s.check("受管 Compose 根目录", root, false, false) {
		return
	}
	for _, candidate := range otaComposeNames {
		file := filepath.Join(root, candidate)
		if composeFileExists(file) {
			s.scan("Compose 项目 "+filepath.Base(root), file, root)
		}
	}
	if depth == 0 {
		return
	}
	dir, err := os.OpenFile(root, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		s.review("受管 Compose 项目", root, "无法读取项目目录")
		return
	}
	defer dir.Close()
	children, err := dir.ReadDir(maxOTAComposeFiles + 1)
	if err != nil && err != io.EOF {
		s.review("受管 Compose 项目", root, "无法枚举项目目录")
		return
	}
	if len(children) > maxOTAComposeFiles {
		s.review("受管 Compose 项目", root, "项目数超过单次扫描范围")
		children = children[:maxOTAComposeFiles]
	}
	for _, child := range children {
		if s.ctx.Err() != nil {
			return
		}
		if resetCopyPattern.MatchString(child.Name()) {
			continue
		}
		path := filepath.Join(root, child.Name())
		if child.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(path)
			if err != nil && !os.IsNotExist(err) {
				s.review("受管 Compose 项目", path, "无法核对项目目录链接")
			}
			if err == nil && info.IsDir() {
				s.scanProjectTree(path, depth-1)
			}
		} else if child.IsDir() {
			s.scanProjectTree(path, depth-1)
		}
	}
}

func composeFileExists(path string) bool {
	_, err := os.Lstat(path)
	return !os.IsNotExist(err)
}

func (s *otaComposeScan) scan(name, path, base string) {
	if s.ctx.Err() != nil {
		return
	}
	if base == "" {
		base = filepath.Dir(path)
	}
	if !rooted(path) || !rooted(base) {
		s.review(name, "", "无法确认 Compose 的绝对路径或项目目录")
		return
	}
	key := [2]string{path, base}
	if s.seen[key] {
		return
	}
	if len(s.seen) >= maxOTAComposeFiles {
		if !s.limited {
			s.limited = true
			s.review("Compose 文件盘点", "", "依赖文件数量超过单次扫描范围")
		}
		return
	}
	s.seen[key] = true
	if !s.check(name+" 的 Compose 文件", path, false, false) {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxOTAComposeSize {
		s.review(name, path, "Compose 文件不可读或超出扫描上限")
		return
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		s.review(name, path, "无法打开 Compose 文件")
		return
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Size() > maxOTAComposeSize {
		s.review(name, path, "Compose 文件在检查期间变更，请重试")
		return
	}
	var model yaml.Node
	decoder := yaml.NewDecoder(io.LimitReader(file, maxOTAComposeSize+1))
	var extra yaml.Node
	if decoder.Decode(&model) != nil || len(model.Content) != 1 || model.Content[0].Kind != yaml.MappingNode ||
		decoder.Decode(&extra) != io.EOF {
		s.review(name, path, "Compose 文件无法按单个 YAML 映射解析")
		return
	}

	if env := filepath.Join(base, ".env"); composeFileExists(env) {
		s.check(name+" 的 .env", env, false, false)
	}
	root := model.Content[0]
	for _, section := range []string{"configs", "secrets"} {
		for _, entry := range composeEntries(composeKey(root, section)) {
			s.path(name+" 的 "+section, base, composeKey(entry, "file"))
		}
	}
	for _, volume := range composeEntries(composeKey(root, "volumes")) {
		options := composeKey(volume, "driver_opts")
		if device := composeKey(options, "device"); device != nil {
			flags := composeKey(options, "o")
			if filepath.IsAbs(device.Value) || (flags != nil && strings.Contains(flags.Value, "bind")) {
				readOnly := flags != nil && strings.Contains(","+flags.Value+",", ",ro,")
				s.bind(name+" 的本地卷", base, device, readOnly)
			} else {
				s.review(name, path, "包含带宿主依赖的本地卷，请核对后端和恢复方式")
			}
		}
	}
	for _, entry := range composeList(composeKey(root, "include")) {
		project := s.path(name+" 的 include 工作目录", base, composeKey(entry, "project_directory"))
		include := entry
		if entry.Kind == yaml.MappingNode {
			include = composeKey(entry, "path")
			s.paths(name+" 的 include 环境文件", base, composeKey(entry, "env_file"), false)
		}
		for _, value := range composeList(include) {
			if child := s.resolve(name+" 的 include", base, value); child != "" {
				childBase := project
				if childBase == "" {
					childBase = filepath.Dir(child)
				}
				s.scan(name, child, childBase)
			}
		}
	}
	for _, service := range composeEntries(composeKey(root, "services")) {
		s.paths(name+" 的 env_file", base, composeKey(service, "env_file"), true)
		s.paths(name+" 的 label_file", base, composeKey(service, "label_file"), false)
		if child := s.resolve(name+" 的 extends", base, composeKey(composeKey(service, "extends"), "file")); child != "" {
			s.scan(name, child, base)
		}
		build := composeKey(service, "build")
		if build != nil {
			contextPath := build
			if build.Kind == yaml.MappingNode {
				contextPath = composeKey(build, "context")
				if contextPath == nil {
					s.check(name+" 的构建目录", base, false, false)
				}
			}
			buildRoot := s.path(name+" 的构建目录", base, contextPath)
			if buildRoot != "" {
				s.path(name+" 的 Dockerfile", buildRoot, composeKey(build, "dockerfile"))
			}
			if composeKey(build, "additional_contexts") != nil {
				s.review(name, path, "包含额外构建目录，请核对其存储")
			}
		}
		for _, volume := range composeList(composeKey(service, "volumes")) {
			if volume.Kind == yaml.MappingNode {
				if kind := composeKey(volume, "type"); kind != nil && kind.Value == "bind" {
					readOnly := composeKey(volume, "read_only")
					s.bind(name, base, composeKey(volume, "source"), readOnly != nil && readOnly.Value == "true")
				}
			} else if volume.Kind == yaml.ScalarNode {
				source, target, ok := strings.Cut(volume.Value, ":")
				if ok && (strings.HasPrefix(source, ".") || strings.HasPrefix(source, "/") || strings.HasPrefix(source, "~") || strings.Contains(source, "$")) {
					ref := *volume
					ref.Value = source
					_, mode, _ := strings.Cut(target, ":")
					s.bind(name, base, &ref, strings.Contains(","+mode+",", ",ro,"))
				}
			}
		}
	}
	// Merge keys and aliases can add dependencies not represented by a literal entry.
	if composeHasAlias(root) {
		s.review(name, path, "包含 YAML 引用或合并，请核对展开后的项目依赖")
	}
}

func (s *otaComposeScan) paths(name, base string, value *yaml.Node, optional bool) {
	for _, entry := range composeList(value) {
		ref := entry
		skipMissing := false
		if entry.Kind == yaml.MappingNode {
			ref = composeKey(entry, "path")
			required := composeKey(entry, "required")
			skipMissing = optional && required != nil && required.Value == "false"
		}
		path := s.resolve(name, base, ref)
		if path != "" && (!skipMissing || composeFileExists(path)) {
			s.check(name, path, false, false)
		}
	}
}

func (s *otaComposeScan) bind(name, base string, value *yaml.Node, readOnly bool) {
	if path := s.resolve(name+" 的绑定", base, value); path != "" {
		s.check(name+" 的绑定", path, !readOnly, true)
	}
}

func (s *otaComposeScan) path(name, base string, value *yaml.Node) string {
	path := s.resolve(name, base, value)
	if path != "" {
		s.check(name, path, false, false)
	}
	return path
}

func (s *otaComposeScan) resolve(name, base string, value *yaml.Node) string {
	if value == nil {
		return ""
	}
	if value.Kind != yaml.ScalarNode || value.Tag != "!!str" || value.Value == "" ||
		strings.ContainsAny(value.Value, "$~\n\r") || strings.Contains(value.Value, "://") ||
		strings.HasPrefix(value.Value, "git@") {
		s.review(name, "", "路径包含变量、外部引用或未支持的格式，请核对展开后的项目配置")
		return ""
	}
	if filepath.IsAbs(value.Value) {
		return filepath.Clean(value.Value)
	}
	return filepath.Join(base, value.Value)
}

func composeKey(node *yaml.Node, key string) *yaml.Node {
	if node != nil && node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				return node.Content[i+1]
			}
		}
	}
	return nil
}

func composeEntries(node *yaml.Node) []*yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	var values []*yaml.Node
	for i := 1; i < len(node.Content); i += 2 {
		values = append(values, node.Content[i])
	}
	return values
}

func composeList(node *yaml.Node) []*yaml.Node {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.SequenceNode {
		return node.Content
	}
	return []*yaml.Node{node}
}

func composeHasAlias(root *yaml.Node) bool {
	nodes := []*yaml.Node{root}
	for len(nodes) != 0 {
		node := nodes[len(nodes)-1]
		nodes = nodes[:len(nodes)-1]
		if node.Kind == yaml.AliasNode || node.Tag == "!!merge" {
			return true
		}
		nodes = append(nodes, node.Content...)
	}
	return false
}

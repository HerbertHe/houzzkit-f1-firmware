package daemon

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

type backupDockerMount struct {
	Type          string `json:"type"`
	Source        string `json:"source,omitempty"`
	Resolved      string `json:"resolvedSource,omitempty"`
	Destination   string `json:"destination"`
	Name          string `json:"volume,omitempty"`
	Driver        string `json:"driver,omitempty"`
	Mode          string `json:"mode,omitempty"`
	Propagation   string `json:"propagation,omitempty"`
	VolumeSubpath string `json:"volumeSubpath,omitempty"`
	VolumeNoCopy  bool   `json:"volumeNoCopy,omitempty"`
	Archived      bool   `json:"archived"`
	ReadOnly      bool   `json:"readOnly"`
}

type backupContainerMapping struct {
	Container    string              `json:"container"`
	Image        string              `json:"image"`
	Project      string              `json:"composeProject,omitempty"`
	Service      string              `json:"composeService,omitempty"`
	WorkingDir   string              `json:"composeWorkingDir,omitempty"`
	ComposeFiles []string            `json:"composeFiles,omitempty"`
	Mounts       []backupDockerMount `json:"mounts"`
}

func backupContainerMounts(container dockerContainer, sources []backupSource, mounts []resetMount) backupContainerMapping {
	labels := container.Config.Labels
	mapping := backupContainerMapping{
		Container:    strings.TrimPrefix(container.Name, "/"),
		Image:        container.Config.Image,
		Project:      labels["com.docker.compose.project"],
		Service:      labels["com.docker.compose.service"],
		WorkingDir:   labels["com.docker.compose.project.working_dir"],
		ComposeFiles: container.composeFiles(),
	}
	for _, mount := range container.Mounts {
		if mount.Type != "bind" && mount.Type != "volume" {
			continue
		}
		entry := backupDockerMount{
			Type: mount.Type, Source: mount.Source, Destination: mount.Destination,
			Name: mount.Name, Driver: mount.Driver, Mode: mount.Mode, Propagation: mount.Propagation, ReadOnly: !mount.RW,
		}
		if mount.Type == "bind" {
			entry.Resolved, _ = resolveDockerHostPath(mount.Source)
			_, entry.Archived = backupDockerPathCoverage(hostDataPath(mount.Source), entry.Resolved, sources, mounts)
		} else {
			for _, spec := range container.HostConfig.Mounts {
				if spec.Type == "volume" && spec.Target == mount.Destination && spec.VolumeOptions != nil {
					entry.VolumeSubpath = spec.VolumeOptions.Subpath
					entry.VolumeNoCopy = spec.VolumeOptions.NoCopy
					break
				}
			}
		}
		mapping.Mounts = append(mapping.Mounts, entry)
	}
	return mapping
}

type backupVolumeMapping struct {
	Name        string `json:"name"`
	Driver      string `json:"driver"`
	BindSource  string `json:"bindSource,omitempty"`
	BindOptions string `json:"bindOptions,omitempty"`
}

func localBindVolume(volume dockerVolume) bool {
	flags := strings.Split(volume.Options["o"], ",")
	return volume.Driver == "local" && filepath.IsAbs(volume.Options["device"]) &&
		(slices.Contains(flags, "bind") || slices.Contains(flags, "rbind"))
}

func dockerMappingSource(mappings []backupContainerMapping, volumes []dockerVolume, sources []backupSource) backupSource {
	definitions := make([]backupVolumeMapping, 0, len(volumes))
	for _, volume := range volumes {
		mapping := backupVolumeMapping{Name: volume.Name, Driver: volume.Driver}
		if localBindVolume(volume) {
			mapping.BindSource = volume.Options["device"]
			mapping.BindOptions = volume.Options["o"]
		}
		definitions = append(definitions, mapping)
	}
	readyVolumes := make(map[string]bool)
	for _, source := range sources {
		if source.Kind == "volume" && source.Status == "ready" {
			readyVolumes[source.Name] = true
		}
	}
	for _, mapping := range mappings {
		for i := range mapping.Mounts {
			if mapping.Mounts[i].Type == "volume" {
				mapping.Mounts[i].Archived = readyVolumes[mapping.Mounts[i].Name]
			}
		}
	}
	overrides, files := backupComposeOverrides(mappings)
	payload, _ := json.MarshalIndent(struct {
		Version    int                      `json:"version"`
		Containers []backupContainerMapping `json:"containers"`
		Volumes    []backupVolumeMapping    `json:"volumes"`
		Overrides  []backupComposeOverride  `json:"composeOverrides,omitempty"`
	}{1, mappings, definitions, overrides}, "", "  ")
	files["docker-mappings.json"] = payload
	source := payloadSource("docker-mappings", "Docker 容器卷和绑定映射", nil)
	source.files = files
	source.Note = "先补齐清单中未归档的宿主数据和卷，再使用 Compose 覆盖文件。覆盖文件禁用绑定源自动创建，并要求卷已存在。"
	return source
}

type backupComposeOverride struct {
	Project        string   `json:"project"`
	File           string   `json:"file,omitempty"`
	ReviewServices []string `json:"reviewServices,omitempty"`
}

type backupComposeVolume struct {
	Type     string                      `json:"type"`
	Source   string                      `json:"source"`
	Target   string                      `json:"target"`
	ReadOnly bool                        `json:"read_only"`
	Volume   *backupComposeVolumeOptions `json:"volume,omitempty"`
	Bind     *backupComposeBindOptions   `json:"bind,omitempty"`
}

type backupComposeBindOptions struct {
	CreateHostPath bool   `json:"create_host_path"`
	Propagation    string `json:"propagation,omitempty"`
	SELinux        string `json:"selinux,omitempty"`
}

type backupComposeVolumeOptions struct {
	NoCopy  bool   `json:"nocopy,omitempty"`
	Subpath string `json:"subpath,omitempty"`
}

type backupComposeExternalVolume struct {
	Name     string `json:"name"`
	External bool   `json:"external"`
}

type backupComposeService struct {
	Volumes []backupComposeVolume `json:"volumes"`
}

func backupComposeOverrides(mappings []backupContainerMapping) ([]backupComposeOverride, map[string][]byte) {
	type project struct {
		services map[string]backupComposeService
		review   map[string]bool
	}
	projects := make(map[string]*project)
	for _, mapping := range mappings {
		if mapping.Project == "" || mapping.Service == "" {
			continue
		}
		group := projects[mapping.Project]
		if group == nil {
			group = &project{services: make(map[string]backupComposeService), review: make(map[string]bool)}
			projects[mapping.Project] = group
		}
		var service backupComposeService
		for _, mount := range mapping.Mounts {
			if !rooted(mount.Destination) ||
				mount.Type == "bind" && !rooted(mount.Source) ||
				mount.Type == "volume" && !volumeName.MatchString(mount.Name) {
				group.review[mapping.Service] = true
				continue
			}
			entry := backupComposeVolume{Type: mount.Type, Target: composeLiteral(mount.Destination), ReadOnly: mount.ReadOnly}
			switch mount.Type {
			case "bind":
				entry.Source = composeLiteral(mount.Source)
				entry.Bind = &backupComposeBindOptions{Propagation: mount.Propagation}
				for _, opt := range strings.Split(mount.Mode, ",") {
					if opt == "z" || opt == "Z" {
						entry.Bind.SELinux = opt
					}
				}
			case "volume":
				entry.Source = mount.Name
				if mount.VolumeNoCopy || mount.VolumeSubpath != "" {
					entry.Volume = &backupComposeVolumeOptions{mount.VolumeNoCopy, composeLiteral(mount.VolumeSubpath)}
				}
			default:
				continue
			}
			service.Volumes = append(service.Volumes, entry)
		}
		slices.SortFunc(service.Volumes, func(a, b backupComposeVolume) int { return strings.Compare(a.Target, b.Target) })
		if previous, ok := group.services[mapping.Service]; ok && !reflect.DeepEqual(previous, service) {
			group.review[mapping.Service] = true
		}
		group.services[mapping.Service] = service
	}
	files := make(map[string][]byte)
	var overrides []backupComposeOverride
	for _, name := range slices.Sorted(maps.Keys(projects)) {
		group := projects[name]
		override := backupComposeOverride{Project: name, ReviewServices: slices.Sorted(maps.Keys(group.review))}
		if len(override.ReviewServices) != 0 {
			// A partial project override would let the omitted service start
			// from its original configuration and silently use empty storage.
			overrides = append(overrides, override)
			continue
		}
		config := struct {
			Services map[string]backupComposeService        `json:"services"`
			Volumes  map[string]backupComposeExternalVolume `json:"volumes"`
		}{make(map[string]backupComposeService), make(map[string]backupComposeExternalVolume)}
		for name, service := range group.services {
			for i := range service.Volumes {
				volume := &service.Volumes[i]
				if volume.Type != "volume" {
					continue
				}
				alias := dataID("restored", volume.Source)
				config.Volumes[alias] = backupComposeExternalVolume{volume.Source, true}
				volume.Source = alias
			}
			if len(service.Volumes) != 0 {
				config.Services[name] = service
			}
		}
		if len(config.Services) != 0 {
			override.File = dataID("compose", name) + ".json"
			files[override.File], _ = json.MarshalIndent(config, "", "  ")
		}
		if override.File != "" {
			overrides = append(overrides, override)
		}
	}
	return overrides, files
}

func composeLiteral(value string) string {
	return strings.ReplaceAll(value, "$", "$$")
}

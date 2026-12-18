package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

var wifiUplinks = []string{"eno2", "eno1", wifiInterface}

const (
	wifiDiagnosticFile = "/run/htool-wifi-failover/status.json"
	wifiRoutingTable   = "28426"
	wifiRouteProtocol  = "242"
	wifiSpecificRule   = "32756"
	wifiDefaultRule    = "32757"
)

func wifiPolicyPath() string { return filepath.Join(wifiData, "external-failover") }

func wifiProbeEnabled() bool {
	_, err := os.Stat(wifiPolicyPath())
	return err == nil
}

type wifiRoute struct {
	Device  string   `json:"dev"`
	Gateway string   `json:"gateway"`
	Metric  int      `json:"metric"`
	Flags   []string `json:"flags"`
}

type wifiProbe struct {
	successes, failures int
	reachable           bool
	tested              bool
}

type wifiFailover struct {
	family, endpoint, secondaryAddress string
	probes                             map[string]*wifiProbe
	active                             wifiRoute
	changed                            time.Time
	reason                             string
	selected                           string
}

func wifiIP(ctx context.Context, family string, args ...string) ([]byte, error) {
	ctx, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	return exec.CommandContext(ctx, "/usr/bin/ip", append([]string{"-" + family}, args...)...).Output()
}

func (f *wifiFailover) prepare(ctx context.Context) error {
	out, err := wifiIP(ctx, f.family, "-json", "rule", "show")
	if err != nil {
		return err
	}
	var rules []struct {
		Priority int `json:"priority"`
	}
	if err := json.Unmarshal(out, &rules); err != nil {
		return err
	}
	for _, rule := range rules {
		if rule.Priority == 32756 || rule.Priority == 32757 {
			return errors.New("Wi-Fi route priorities are already in use")
		}
	}
	return nil
}

func (f *wifiFailover) clear(ctx context.Context) {
	for _, priority := range []string{wifiDefaultRule, wifiSpecificRule} {
		_, _ = wifiIP(ctx, f.family, "rule", "del", "priority", priority, "protocol", wifiRouteProtocol)
	}
	_, _ = wifiIP(ctx, f.family, "route", "flush", "table", wifiRoutingTable, "proto", wifiRouteProtocol)
	f.active = wifiRoute{}
}

func (f *wifiFailover) selectRoute(ctx context.Context, route wifiRoute) error {
	if f.active.Device == route.Device && f.active.Gateway == route.Gateway {
		return nil
	}
	args := []string{"route", "replace", "default", "dev", route.Device, "table", wifiRoutingTable, "proto", wifiRouteProtocol}
	if route.Gateway != "" {
		args = append(args, "via", route.Gateway, "onlink")
	}
	if f.active.Device == "" {
		if err := f.prepare(ctx); err != nil {
			return err
		}
		if _, err := wifiIP(ctx, f.family, "rule", "add", "priority", wifiSpecificRule, "lookup", "main",
			"suppress_prefixlength", "0", "protocol", wifiRouteProtocol); err != nil {
			return err
		}
		if _, err := wifiIP(ctx, f.family, "rule", "add", "priority", wifiDefaultRule, "lookup", wifiRoutingTable,
			"protocol", wifiRouteProtocol); err != nil {
			f.clear(ctx)
			return err
		}
	}
	if _, err := wifiIP(ctx, f.family, args...); err != nil {
		f.clear(ctx)
		return err
	}
	f.active, f.changed = route, time.Now()
	f.reason, f.selected = "preferred_failed", route.Device
	log.Printf("Wi-Fi fallback: IPv%s default via %s", f.family, route.Device)
	return nil
}

func (f *wifiFailover) update(ctx context.Context) error {
	data, err := wifiIP(ctx, f.family, "-json", "route", "show", "table", "main", "default")
	if err != nil {
		return err
	}
	var routes []wifiRoute
	if err := json.Unmarshal(data, &routes); err != nil {
		return err
	}
	slices.SortStableFunc(routes, func(a, b wifiRoute) int { return a.Metric - b.Metric })
	available := make(map[string]wifiRoute)
	released := wifiUnavailableForSetup()
	for _, route := range routes {
		if released && route.Device == wifiInterface {
			continue
		}
		if !slices.Contains(wifiUplinks, route.Device) || slices.Contains(route.Flags, "linkdown") ||
			slices.Contains(route.Flags, "dead") || len(wifiAddresses(route.Device)) == 0 {
			continue
		}
		if _, exists := available[route.Device]; !exists {
			available[route.Device] = route
		}
	}
	if _, exists := available[f.active.Device]; f.active.Device != "" && !exists {
		f.clear(ctx)
		f.changed = time.Now()
		f.reason, f.selected = "route_lost", ""
	}
	for _, name := range wifiUplinks {
		p := f.probes[name]
		if _, ok := available[name]; !ok {
			*p = wifiProbe{}
			continue
		}
		p.tested = true
		p.reachable = f.probe(ctx, name)
		if p.reachable {
			p.failures = 0
			p.successes = min(3, p.successes+1)
		} else {
			p.successes = 0
			p.failures = min(3, p.failures+1)
		}
	}
	baseline := ""
	for _, route := range routes {
		if released && route.Device == wifiInterface {
			continue
		}
		if route.Device == "" || slices.Contains(route.Flags, "linkdown") || slices.Contains(route.Flags, "dead") {
			continue
		}
		if _, ok := available[route.Device]; !ok {
			// Leave custom default gateways and VPN routes to their administrator.
			f.clear(ctx)
			return nil
		}
		baseline = route.Device
		break
	}
	if baseline == "" {
		f.clear(ctx)
		return nil
	}
	current := f.active.Device
	if current == "" {
		current = baseline
	}
	for _, name := range wifiUplinks {
		if f.probes[name].successes < 3 {
			continue
		}
		if name == current {
			if f.active.Device != "" {
				return f.selectRoute(ctx, available[name])
			}
			return nil
		}
		if f.probes[current].failures < 3 &&
			(slices.Index(wifiUplinks, name) > slices.Index(wifiUplinks, current) || time.Since(f.changed) < 30*time.Second) {
			return nil
		}
		if name == baseline {
			f.clear(ctx)
			f.changed = time.Now()
			f.reason, f.selected = "preferred_restored", name
			log.Printf("Wi-Fi fallback: IPv%s restored system route via %s", f.family, name)
			return nil
		}
		return f.selectRoute(ctx, available[name])
	}
	if f.probes[current].failures >= 3 && f.active.Device != "" {
		f.clear(ctx)
	}
	return nil
}

func (f *wifiFailover) probe(ctx context.Context, name string) bool {
	test := func(url string, extra ...string) bool {
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		args := []string{"--disable", "--noproxy", "*", "--silent", "--fail",
			"--interface", "if!" + name, "-" + f.family, "--output", "/dev/null", "--write-out", "%{http_code}"}
		out, err := exec.CommandContext(probe, "/usr/bin/curl", append(append(args, extra...), url)...).Output()
		return err == nil && string(out) == "200"
	}
	return test(f.endpoint) || test("https://dns.google/resolve?name=example.com&type=A",
		"--resolve", "dns.google:443:"+f.secondaryAddress)
}

type wifiFamilyDiagnostic struct {
	Links      map[string]string `json:"links"`
	LastChange *time.Time        `json:"last_change,omitempty"`
	Reason     string            `json:"reason,omitempty"`
	Selected   string            `json:"selected,omitempty"`
	Error      bool              `json:"error,omitempty"`
}

func (f *wifiFailover) diagnostic(failed bool) wifiFamilyDiagnostic {
	d := wifiFamilyDiagnostic{Links: make(map[string]string), Reason: f.reason, Selected: f.selected, Error: failed}
	if !f.changed.IsZero() {
		d.LastChange = &f.changed
	}
	for name, probe := range f.probes {
		switch {
		case !probe.tested:
			d.Links[name] = "no_route"
		case probe.reachable:
			d.Links[name] = "reachable"
		case probe.failures >= 3:
			d.Links[name] = "unconfirmed"
		default:
			d.Links[name] = "checking"
		}
	}
	return d
}

func readWiFiDiagnostics() map[string]wifiFamilyDiagnostic {
	if !wifiProbeEnabled() {
		return nil
	}
	var result map[string]wifiFamilyDiagnostic
	data, err := os.ReadFile(wifiDiagnosticFile)
	if err == nil {
		_ = json.Unmarshal(data, &result)
	}
	return result
}

// Only change resolved's fallback link selection. Configured routing domains
// and the DNS servers supplied by each link still belong to networkd.
type wifiResolver struct {
	prior map[string]string
}

func wifiResolve(ctx context.Context, link string, value ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/resolvectl", append([]string{"default-route", link}, value...)...).Output()
	return strings.TrimSpace(string(out)), err
}

func (r *wifiResolver) sync(ctx context.Context, selected []string) {
	if r.prior == nil {
		r.prior = make(map[string]string)
	}
	for _, name := range wifiUplinks {
		result, err := wifiResolve(ctx, name)
		if err != nil {
			// Link removal discards its resolved state.
			if _, statErr := os.Stat(filepath.Join("/sys/class/net", name)); errors.Is(statErr, os.ErrNotExist) {
				delete(r.prior, name)
			}
			continue
		}
		fields := strings.Fields(result)
		if len(fields) == 0 {
			continue
		}
		current := fields[len(fields)-1]
		if current != "yes" && current != "no" && current != "auto" {
			continue
		}
		if len(selected) == 0 {
			if old, ok := r.prior[name]; ok {
				if _, err := wifiResolve(ctx, name, old); err == nil {
					delete(r.prior, name)
				}
			}
			continue
		}
		want := "no"
		if slices.Contains(selected, name) {
			want = "yes"
		}
		if current == want {
			continue
		}
		if _, err := wifiResolve(ctx, name, want); err == nil {
			if _, saved := r.prior[name]; !saved {
				r.prior[name] = current
			}
		}
	}
}

func runWiFiFailover() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	families := []wifiFailover{
		{family: "4", endpoint: "https://1.1.1.1/cdn-cgi/trace", secondaryAddress: "8.8.8.8"},
		{family: "6", endpoint: "https://[2606:4700:4700::1111]/cdn-cgi/trace", secondaryAddress: "[2001:4860:4860::8888]"},
	}
	var resolver wifiResolver
	clear := func() {
		resolver.sync(context.Background(), nil)
		for i := range families {
			families[i].clear(context.Background())
		}
	}
	clear()
	defer clear()
	for i := range families {
		families[i].probes = make(map[string]*wifiProbe)
		for _, name := range wifiUplinks {
			families[i].probes[name] = &wifiProbe{}
		}
	}
	for ctx.Err() == nil {
		if wifiProbeEnabled() {
			var active []string
			diagnostics := make(map[string]wifiFamilyDiagnostic)
			for i := range families {
				err := families[i].update(ctx)
				if err != nil && ctx.Err() == nil {
					log.Print(fmt.Errorf("Wi-Fi fallback IPv%s: %w", families[i].family, err))
				}
				diagnostics[families[i].family] = families[i].diagnostic(err != nil)
				if name := families[i].active.Device; name != "" {
					active = append(active, name)
				}
			}
			resolver.sync(ctx, active)
			if data, err := json.Marshal(diagnostics); err == nil {
				if err := atomicWrite(wifiDiagnosticFile, data); err != nil {
					log.Printf("Wi-Fi fallback: write diagnostics: %v", err)
				}
			}
		} else {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
	}
}

func setWiFiFailover(enabled bool) error {
	if err := os.MkdirAll(wifiData, 0700); err != nil {
		return err
	}
	path := wifiPolicyPath()
	previous := wifiProbeEnabled()
	if enabled == previous {
		return nil
	}
	store := func(enabled bool) error {
		if enabled {
			return atomicWrite(path, []byte("enabled\n"))
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncDirectory(wifiData)
	}
	if err := store(enabled); err != nil {
		return err
	}
	action := "stop"
	if enabled {
		action = "start"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err := exec.CommandContext(ctx, "/usr/bin/systemctl", action, "htool-wifi-failover.service").Run()
	if err != nil {
		return errors.Join(err, store(previous))
	}
	return nil
}

package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const accountSocket = "/run/htool-account.sock"

func activatedListener() (net.Listener, error) {
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
		return nil, errors.New("expected one systemd socket")
	}
	file := os.NewFile(3, "htool-systemd")
	defer file.Close()
	return net.FileListener(file)
}

func certificate(path string, ip net.IP) (tls.Certificate, error) {
	if data, err := os.ReadFile(path); err == nil {
		return tls.X509KeyPair(data, data)
	} else if !errors.Is(err, os.ErrNotExist) {
		return tls.Certificate{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	if serial.Sign() == 0 {
		serial.SetInt64(1)
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "Houzzkit Force1"},
		DNSNames:     []string{deviceHostname},
		NotBefore:    time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2050, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip != nil {
		template.IPAddresses = []net.IP{ip}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	data := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private})...)
	if err := atomicWrite(path, data); err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(data, data)
}

// The accepted socket address reflects DHCP changes without a service restart.
func deviceCertificates(dir string) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	var mu sync.Mutex
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		filename := deviceHostname + ".pem"
		var ip net.IP
		if !isDeviceHostname(hello.ServerName) {
			local, ok := hello.Conn.LocalAddr().(*net.TCPAddr)
			if !ok || local.IP.To16() == nil {
				return nil, errors.New("missing local TLS address")
			}
			ip = local.IP.To16()
			filename = "ip-" + hex.EncodeToString(ip) + ".pem"
		}
		mu.Lock()
		defer mu.Unlock()
		cert, err := certificate(filepath.Join(dir, filename), ip)
		return &cert, err
	}
}

func runWeb(listener net.Listener) error {
	identityDir := os.Getenv("HTOOL_WEB_IDENTITY")
	if identityDir == "" {
		identityDir = "/var/lib/htool-web"
	}
	server := &http.Server{
		Handler:           newWebHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      40 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8192,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: deviceCertificates(identityDir)},
	}
	log.Print("F1 boot: starting workbench HTTPS listener")
	return server.ServeTLS(listener, "", "")
}

func webUID() (uint32, error) {
	webUser, err := user.Lookup("htool")
	if err != nil {
		return 0, err
	}
	uid, err := strconv.ParseUint(webUser.Uid, 10, 32)
	if err != nil || uid == 0 {
		return 0, errors.New("invalid htool account UID")
	}
	return uint32(uid), nil
}

func runAccounts(listener net.Listener) error {
	uid, err := webUID()
	if err != nil {
		return err
	}
	service := &setup{
		accounts:  systemAccounts{},
		statePath: "/var/lib/htool-account/setup.json",
		guardPath: "/etc/htool/initialized.json",
		freshPath: "/etc/htool/uninitialized",
		resetPath: filepath.Join(maintenanceDir, resetFile),
	}
	if path := os.Getenv("HTOOL_ACCOUNT_IDENTITY"); path != "" {
		service.statePath = path
		service.guardPath = filepath.Join(filepath.Dir(path), "initialized.json")
		service.checkpointPath = filepath.Join(filepath.Dir(path), "accounts.json")
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer conn.Close()
			if !isPeer(conn, uid) {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
			var message accountRequest
			if decodeJSON(conn, &message) != nil {
				return
			}
			var reply result
			switch {
			case message.Setup != nil && message.Login == nil:
				reply = service.apply(*message.Setup)
			case message.Setup == nil && message.Login != nil && validLoginPassword(*message.Login):
				reply = service.authenticate(*message.Login)
			case message.Setup == nil && message.Login == nil:
				reply = service.status()
			default:
				reply = result{Code: 400}
			}
			_ = json.NewEncoder(conn).Encode(reply)
		}()
	}
}

// Run dispatches the htoold command-line entry points.
func Run() {
	if len(os.Args) == 3 && os.Args[1] == "mcp" {
		if err := runMCPStdio(context.Background(), os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "mcp-authorized-keys" {
		if err := mcpAuthorizedKeys(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "ota-panel-status" {
		status, _ := inspectOTAPanel("/")
		_ = json.NewEncoder(os.Stdout).Encode(status)
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "activate-ota-panel" {
		if err := activateOTAPanel(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && (os.Args[1] == "check-ota-runtime-cleanup" || os.Args[1] == "check-docker-backup" || os.Args[1] == "ota-docker-reference-digest" ||
		os.Args[1] == "ota-docker-store-snapshot" || os.Args[1] == "ota-docker-store-digest") {
		if os.Geteuid() != 0 {
			log.Fatal("OTA runtime inspection requires root")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := reportOTADockerReferences(ctx, os.Args[1]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "check-ota-compose-cleanup" {
		if os.Geteuid() != 0 {
			log.Fatal("OTA runtime inspection requires root")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := checkDormantDeploymentReferences(ctx, os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "ota-runtime-plan" {
		if os.Geteuid() != 0 {
			log.Fatal("OTA runtime inspection requires root")
		}
		if err := directoryRuntimeReport(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && (os.Args[1] == "check-ota-identity" || os.Args[1] == "check-directory-ota-identity") {
		if err := checkLiveOTAIdentity(os.Args[1] == "check-ota-identity"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if (len(os.Args) == 3 || len(os.Args) == 4) && os.Args[1] == "prepare-directory-ota" {
		previous := ""
		if len(os.Args) == 4 {
			previous = os.Args[3]
		}
		if err := prepareDirectoryIdentity(os.Args[2], previous); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && (os.Args[1] == "capture-ota-identity" || os.Args[1] == "restore-ota-identity") {
		if err := offlineOTAIdentity(os.Args[1] == "restore-ota-identity"); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "check-bluetooth-userdata" {
		if err := checkApplicationDir(userdataBluetooth, 0700, true); err != nil {
			log.Fatalf("F1 boot: Bluetooth pairing storage unavailable: %v", err)
		}
		log.Print("F1 boot: Bluetooth pairing storage ready")
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "check-panel-userdata" {
		if err := checkPanelUserdata(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "prepare-userdata-identity" {
		if err := prepareUserdataIdentity(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "apply-factory-reset" {
		if err := applyFactoryReset(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "recover-restore" {
		if err := recoverRestoreCLI(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "backup" {
		if err := backupCLI(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "ssd-runtime-allowed" {
		if err := ssdRuntimeAllowed(); err != nil {
			log.Print(err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && (os.Args[1] == "ssd-prepare-runtime" || os.Args[1] == "ssd-check-runtime") {
		if err := ssdPrepareRuntime(os.Args[2], os.Args[1] == "ssd-check-runtime"); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "ssd-ota-runtime" {
		if err := ssdOTARuntime(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "watch-ssd-runtime" {
		if err := watchSSDRuntime(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "resume-ssd-runtime" {
		if err := resumeSSDMigrationApplications(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "mount-ssd" {
		if err := mountConfiguredSSD(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "tailscale-allowed" {
		enabled, err := prepareTailscaleBoot()
		if err != nil {
			// systemd treats 255 from ExecCondition as a start failure, so
			// the optional service retries unavailable state.
			os.Exit(255)
		}
		if !enabled {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "tailscale-daemon" {
		if err := runTailscaleDaemon(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "wifi-failover" {
		runWiFiFailover()
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "wifi-prepare" {
		if err := prepareWiFi(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) != 2 {
		log.Fatal("usage: htoold web|redirect|account|hardware|maintenance|firmware-check|backup")
	}
	listener, err := activatedListener()
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	switch os.Args[1] {
	case "web":
		err = runWeb(listener)
	case "redirect":
		server := &http.Server{
			Handler:           http.HandlerFunc(redirectHTTPS),
			ReadHeaderTimeout: 5 * time.Second,
			WriteTimeout:      5 * time.Second,
			IdleTimeout:       15 * time.Second,
			MaxHeaderBytes:    8192,
		}
		err = server.Serve(listener)
	case "account":
		err = runAccounts(listener)
	case "hardware":
		err = runHardware(listener)
	case "mcp-broker":
		err = runMCPBroker(listener)
	case "maintenance":
		err = runMaintenance(listener)
	case "tailscale-control":
		err = runTailscaleController(listener)
	case "firmware-check":
		err = runFirmwareCheck(listener)
	default:
		err = errors.New("usage: htoold web|redirect|account|hardware|maintenance|firmware-check|backup")
	}
	log.Fatal(err)
}

package daemon

import (
	"crypto/tls"
	"errors"
	"log"
	"net/http"
	"os"
	"time"
)

const webProbeInterval = 2 * time.Second
const webReadinessGrace = 6 * time.Second
const statusLEDBrightness = "/sys/class/leds/houzzkit::status/brightness"

func workbenchReady(client *http.Client, endpoint string) bool {
	req, err := http.NewRequest(http.MethodHead, endpoint, nil)
	if err != nil {
		return false
	}
	response, err := client.Do(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	location := response.Header.Get("Location")
	return response.StatusCode == http.StatusFound && (location == "/welcome" || location == "/login")
}

func monitorStatusLED() {
	// The fixed loopback listener uses a device-generated certificate.
	// Never send credentials or follow redirects from the probe.
	client := &http.Client{
		Timeout: time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	tick := time.NewTicker(webProbeInterval)
	defer tick.Stop()
	last := ""
	reported := false
	var readyAt time.Time
	for {
		if workbenchReady(client, "https://127.0.0.1/") {
			readyAt = time.Now()
		}
		state := "0"
		if time.Since(readyAt) < webReadinessGrace {
			state = "1"
		}
		if state != last {
			err := os.WriteFile(statusLEDBrightness, []byte(state+"\n"), 0)
			switch {
			case err == nil:
				last = state
				reported = false
			case !errors.Is(err, os.ErrNotExist) && !reported:
				log.Printf("workbench status LED: %v", err)
				reported = true
			}
		}
		<-tick.C
	}
}

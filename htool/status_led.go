package main

import (
	"context"
	"errors"
	"log"
	"os"
	"strconv"
	"time"
)

const webHeartbeatPath = "/run/htool-web/heartbeat"
const webHeartbeatInterval = 2 * time.Second
const webHeartbeatTimeout = 6 * time.Second
const statusLEDBrightness = "/sys/class/leds/houzzkit::status/brightness"

func pulseWebHeartbeat(ctx context.Context) {
	tick := time.NewTicker(webHeartbeatInterval)
	defer tick.Stop()
	reported := false
	for {
		data := []byte(strconv.FormatInt(time.Now().UnixNano(), 10))
		if err := os.WriteFile(webHeartbeatPath, data, 0600); err != nil && !reported {
			log.Printf("workbench heartbeat: %v", err)
			reported = true
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func webHeartbeatFresh(now, modified time.Time) bool {
	age := now.Sub(modified)
	return age >= 0 && age <= webHeartbeatTimeout
}

func monitorStatusLED() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	last := ""
	reported := false
	for {
		state := "0"
		if info, err := os.Stat(webHeartbeatPath); err == nil && webHeartbeatFresh(time.Now(), info.ModTime()) {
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

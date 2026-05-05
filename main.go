package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	device := flag.String("device", "", "hidraw device path (auto-detect if empty)")
	source := flag.String("source", "", "PulseAudio source (default: @DEFAULT_MONITOR@)")
	flag.Parse()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)

	done := make(chan struct{})
	go func() {
		<-sig
		close(done)
	}()

	ac, err := StartCapture(*source)
	if err != nil {
		log.Fatal(err)
	}
	defer ac.Close()

	audioBuf := make([]byte, samplesPerReport)
	comp := NewCompressor()
	haptic := NewHapticOverlay()
	haptic.StartEvdev()

	for {
		ds, devPath := connectDualSense(*device, done)
		if ds == nil {
			return
		}
		fmt.Printf("DualSense found: %s\n", devPath)
		fmt.Println("Streaming audio haptics... (Ctrl+C to stop)")

		disconnected := false
		for !disconnected {
			select {
			case <-done:
				fmt.Println("\nStopping...")
				ds.Close()
				return
			default:
			}

			if err := ac.ReadSamples(audioBuf); err != nil {
				log.Printf("audio read error: %v", err)
				ds.Close()
				return
			}

			// u8 → s8 conversion
			for i := range audioBuf {
				audioBuf[i] ^= 0x80
			}

			comp.Process(audioBuf)
			haptic.Overlay(audioBuf)

			if err := ds.SendAudio(audioBuf); err != nil {
				fmt.Printf("\nDisconnected: %v\n", err)
				ds.Close()
				disconnected = true
			}
		}
	}
}

func connectDualSense(manualDevice string, done <-chan struct{}) (*DualSense, string) {
	mac := FindDualSenseMAC()
	btAttempted := false

	for {
		select {
		case <-done:
			return nil, ""
		default:
		}

		devPath := manualDevice
		if devPath == "" {
			var err error
			devPath, err = FindDualSenseHidraw()
			if err != nil {
				if !btAttempted && mac != "" {
					fmt.Printf("\rReconnecting BT (%s)...", mac)
					ReconnectBT(mac)
					btAttempted = true
					time.Sleep(3 * time.Second)
				} else {
					fmt.Printf("\rWaiting for DualSense...")
					time.Sleep(2 * time.Second)
					btAttempted = false
				}
				continue
			}
		}

		time.Sleep(500 * time.Millisecond)

		ds, err := OpenDualSense(devPath)
		if err != nil {
			time.Sleep(1 * time.Second)
			continue
		}
		return ds, devPath
	}
}

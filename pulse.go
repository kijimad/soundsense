package main

import (
	"fmt"
	"io"
	"os/exec"
	"sync"
)

const (
	hapticRate     = 3000
	hapticChannels = 2
	hapticFormat   = "u8" // unsigned 8-bit (parec doesn't support s8)
	// 64 bytes per report = 32 stereo frames at 3000Hz
	samplesPerReport = 64
)

type AudioCapture struct {
	cmd    *exec.Cmd
	stdout io.ReadCloser
	mu     sync.Mutex
	latest [samplesPerReport]byte
	ready  bool
}

func StartCapture(source string) (*AudioCapture, error) {
	if source == "" {
		source = "@DEFAULT_MONITOR@"
	}

	args := []string{
		fmt.Sprintf("--format=%s", hapticFormat),
		fmt.Sprintf("--channels=%d", hapticChannels),
		fmt.Sprintf("--rate=%d", hapticRate),
		fmt.Sprintf("--device=%s", source),
		"--raw",
		"--latency-msec=1",
	}

	cmd := exec.Command("parec", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("pipe parec stdout: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start parec: %w (is pulseaudio-utils installed?)", err)
	}

	ac := &AudioCapture{cmd: cmd, stdout: stdout}
	go ac.readLoop()
	return ac, nil
}

// readLoop continuously reads from parec, always keeping only the latest chunk.
func (ac *AudioCapture) readLoop() {
	var tmp [samplesPerReport]byte
	for {
		_, err := io.ReadFull(ac.stdout, tmp[:])
		if err != nil {
			return
		}
		ac.mu.Lock()
		ac.latest = tmp
		ac.ready = true
		ac.mu.Unlock()
	}
}

// ReadSamples copies the most recent 64 bytes of audio into buf.
func (ac *AudioCapture) ReadSamples(buf []byte) error {
	ac.mu.Lock()
	copy(buf[:samplesPerReport], ac.latest[:])
	ac.mu.Unlock()
	return nil
}

func (ac *AudioCapture) Close() error {
	if ac.cmd.Process != nil {
		ac.cmd.Process.Kill()
	}
	return ac.cmd.Wait()
}

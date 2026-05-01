package main

import (
	"fmt"
	"io"
	"os/exec"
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

	return &AudioCapture{cmd: cmd, stdout: stdout}, nil
}

// ReadSamples reads exactly 64 bytes of audio (32 stereo s8 frames).
func (ac *AudioCapture) ReadSamples(buf []byte) error {
	_, err := io.ReadFull(ac.stdout, buf[:samplesPerReport])
	return err
}

func (ac *AudioCapture) Close() error {
	if ac.cmd.Process != nil {
		ac.cmd.Process.Kill()
	}
	return ac.cmd.Wait()
}

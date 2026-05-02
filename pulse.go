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
	frames chan [samplesPerReport]byte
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
		"--process-time-msec=1",
	}

	cmd := exec.Command("parec", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("pipe parec stdout: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start parec: %w (is pulseaudio-utils installed?)", err)
	}

	// Buffer 1 frame: readLoop produces, ticker consumes.
	// If consumer is slow, readLoop drops oldest to stay real-time.
	ac := &AudioCapture{cmd: cmd, stdout: stdout, frames: make(chan [samplesPerReport]byte, 1)}
	go ac.readLoop()
	return ac, nil
}

// readLoop continuously reads from parec and sends frames to the channel.
// If the channel is full (consumer not ready), it drains the old frame first
// to ensure we always have the freshest data without accumulating lag.
func (ac *AudioCapture) readLoop() {
	var tmp [samplesPerReport]byte
	for {
		_, err := io.ReadFull(ac.stdout, tmp[:])
		if err != nil {
			close(ac.frames)
			return
		}
		select {
		case ac.frames <- tmp:
		default:
			// Drop the old frame, push the new one
			<-ac.frames
			ac.frames <- tmp
		}
	}
}

// ReadSamples receives the next audio frame. Blocks until data is available.
func (ac *AudioCapture) ReadSamples(buf []byte) error {
	frame, ok := <-ac.frames
	if !ok {
		return fmt.Errorf("audio capture closed")
	}
	copy(buf[:samplesPerReport], frame[:])
	return nil
}

func (ac *AudioCapture) Close() error {
	if ac.cmd.Process != nil {
		ac.cmd.Process.Kill()
	}
	return ac.cmd.Wait()
}

package main

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	reportID   = 0x32
	reportSize = 142 // 1 (id) + 137 (payload) + 4 (crc)

	sampleSize = 64 // bytes of audio per report (32 stereo frames)

	// Packet offsets within the report
	pkt11Offset = 2  // packet 0x11 starts here
	pkt12Offset = 11 // packet 0x12 starts here (2 + 9)
	audioOffset = 13 // audio data starts here (11 + 2 header)
	crcOffset   = 138
)

// Pre-computed CRC32 state after processing seed byte 0xA2
var crcSeedState = func() uint32 {
	return crc32.Update(0, crc32.IEEETable, []byte{0xA2})
}()

type DualSense struct {
	file    *os.File
	path    string
	report  [reportSize]byte
	counter uint8
}

// FindDualSenseHidraw finds the hidraw device for a BT DualSense controller.
func FindDualSenseHidraw() (string, error) {
	matches, err := filepath.Glob("/sys/class/hidraw/hidraw*/device/uevent")
	if err != nil {
		return "", err
	}
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		content := string(data)
		if !strings.Contains(content, "054C") {
			continue
		}
		if !strings.Contains(content, "0CE6") && !strings.Contains(content, "0DF2") {
			continue
		}
		if !strings.Contains(content, "0005:") { // BT only
			continue
		}
		base := filepath.Dir(filepath.Dir(path))
		name := filepath.Base(base)
		return "/dev/" + name, nil
	}
	return "", fmt.Errorf("no Bluetooth DualSense found")
}

func FindDualSenseMAC() string {
	matches, _ := filepath.Glob("/sys/class/hidraw/hidraw*/device/uevent")
	for _, path := range matches {
		data, _ := os.ReadFile(path)
		content := string(data)
		if !strings.Contains(content, "054C") || (!strings.Contains(content, "0CE6") && !strings.Contains(content, "0DF2")) {
			continue
		}
		for _, line := range strings.Split(content, "\n") {
			if strings.HasPrefix(line, "HID_UNIQ=") {
				return strings.TrimPrefix(line, "HID_UNIQ=")
			}
		}
	}
	out, err := exec.Command("bluetoothctl", "devices", "Paired").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "dualsense") || strings.Contains(lower, "wireless controller") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				return fields[1]
			}
		}
	}
	return ""
}

func ReconnectBT(mac string) {
	if mac == "" {
		return
	}
	exec.Command("bluetoothctl", "connect", mac).Run()
}

func OpenDualSense(devicePath string) (*DualSense, error) {
	f, err := os.OpenFile(devicePath, os.O_WRONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", devicePath, err)
	}
	ds := &DualSense{file: f, path: devicePath}
	ds.initReport()
	return ds, nil
}

func (ds *DualSense) initReport() {
	r := &ds.report
	r[0] = reportID
	r[1] = 0x00 // tag=0, seq=0

	// Packet 0x11: control/enable haptic audio
	r[pkt11Offset] = 0x91   // pid=0x11 | sized=1<<7
	r[pkt11Offset+1] = 0x07 // length=7
	r[pkt11Offset+2] = 0xFE // enable flags
	r[pkt11Offset+3] = 0x00
	r[pkt11Offset+4] = 0x00
	r[pkt11Offset+5] = 0x00
	r[pkt11Offset+6] = 0x00
	r[pkt11Offset+7] = 0xFF
	r[pkt11Offset+8] = 0x00 // counter (incremented each send)

	// Packet 0x12: audio data header
	r[pkt12Offset] = 0x92   // pid=0x12 | sized=1<<7
	r[pkt12Offset+1] = 0x40 // length=64
	// audio data at audioOffset..audioOffset+63 (initialized to zero)
}

// SendAudio writes 64 bytes of audio data (s8, stereo, 3000Hz) as a haptic report.
func (ds *DualSense) SendAudio(samples []byte) error {
	// Copy audio samples into report
	copy(ds.report[audioOffset:audioOffset+sampleSize], samples)

	// Increment counter
	ds.counter++
	ds.report[pkt11Offset+8] = ds.counter

	// Compute CRC32 over report[0..137] with 0xA2 seed
	crc := crc32.Update(crcSeedState, crc32.IEEETable, ds.report[:crcOffset])
	binary.LittleEndian.PutUint32(ds.report[crcOffset:], crc)

	n, err := ds.file.Write(ds.report[:])
	if err != nil {
		return fmt.Errorf("write hidraw: %w", err)
	}
	if n != reportSize {
		return fmt.Errorf("write hidraw: wrote %d, expected %d", n, reportSize)
	}
	return nil
}

func (ds *DualSense) GetReport() []byte {
	return ds.report[:]
}

func (ds *DualSense) Close() error {
	// Send silence before closing
	ds.SendAudio(make([]byte, sampleSize))
	return ds.file.Close()
}

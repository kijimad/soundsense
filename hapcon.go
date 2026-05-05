package main

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// evdev constants
const (
	evKey = 0x01
	evAbs = 0x03

	btnSouth  = 0x130
	btnEast   = 0x131
	btnNorth  = 0x133
	btnWest   = 0x134
	btnTL     = 0x136
	btnTR     = 0x137
	btnTL2    = 0x138
	btnTR2    = 0x139
	btnSelect = 0x13a
	btnStart  = 0x13b
	btnMode   = 0x13c
	btnThumbL = 0x13d
	btnThumbR = 0x13e

	absX     = 0x00
	absY     = 0x01
	absRX    = 0x03
	absRY    = 0x04
	absHat0X = 0x10
	absHat0Y = 0x11

	stickDeadzone = 15

	eviocgname = 0x81004506

	// Virtual buttons for axis edges
	vbtnDpadLeft  = 0x1000
	vbtnDpadRight = 0x1001
	vbtnDpadUp    = 0x1002
	vbtnDpadDown  = 0x1003
	vbtnLSLeft    = 0x1010
	vbtnLSRight   = 0x1011
	vbtnLSUp      = 0x1012
	vbtnLSDown    = 0x1013
	vbtnRSLeft    = 0x1020
	vbtnRSRight   = 0x1021
	vbtnRSUp      = 0x1022
	vbtnRSDown    = 0x1023
)

type inputEvent struct {
	Time  syscall.Timeval
	Type  uint16
	Code  uint16
	Value int32
}

// pulseType defines the haptic waveform to overlay on the audio stream
type pulseType struct {
	amplitude float64 // peak amplitude (0..1)
	freqHz    float64 // pulse frequency
	decayMs   float64 // exponential decay time in ms
}

var (
	clickPulse = pulseType{amplitude: 1.0, freqHz: 150, decayMs: 25}
	pressPulse = pulseType{amplitude: 1.0, freqHz: 120, decayMs: 30}
	thudPulse  = pulseType{amplitude: 1.0, freqHz: 80, decayMs: 40}
	tickPulse  = pulseType{amplitude: 0.8, freqHz: 180, decayMs: 20}
	axisPulse  = pulseType{amplitude: 0.9, freqHz: 140, decayMs: 22}
)

// hapticProfile maps button codes to pulse types for press and release
type hapticProfile struct {
	press   pulseType
	release pulseType
}

func defaultHapticProfile() map[uint16]hapticProfile {
	click := hapticProfile{press: clickPulse, release: pulseType{amplitude: 0.6, freqHz: 180, decayMs: 15}}
	press := hapticProfile{press: pressPulse, release: pulseType{amplitude: 0.7, freqHz: 150, decayMs: 18}}
	thud := hapticProfile{press: thudPulse, release: pulseType{amplitude: 0.7, freqHz: 100, decayMs: 20}}
	tick := hapticProfile{press: tickPulse, release: pulseType{amplitude: 0.5, freqHz: 200, decayMs: 12}}
	axis := hapticProfile{press: axisPulse, release: pulseType{amplitude: 0.6, freqHz: 160, decayMs: 15}}

	return map[uint16]hapticProfile{
		btnSouth: click, btnEast: click, btnNorth: click, btnWest: click,
		btnTL: press, btnTR: press,
		btnTL2: thud, btnTR2: thud,
		btnThumbL: tick, btnThumbR: tick,
		btnSelect: click, btnStart: click, btnMode: tick,
		vbtnDpadLeft: axis, vbtnDpadRight: axis, vbtnDpadUp: axis, vbtnDpadDown: axis,
		vbtnLSLeft: axis, vbtnLSRight: axis, vbtnLSUp: axis, vbtnLSDown: axis,
		vbtnRSLeft: axis, vbtnRSRight: axis, vbtnRSUp: axis, vbtnRSDown: axis,
	}
}

// activePulse tracks a currently playing pulse overlay
type activePulse struct {
	pulse    pulseType
	startIdx int64 // sample index when this pulse started
}

// HapticOverlay reads evdev and generates audio-domain haptic pulses
type HapticOverlay struct {
	mu       sync.Mutex
	pulses   []activePulse
	sampleNo int64 // global sample counter
	profile  map[uint16]hapticProfile
	sticks   *stickState
}

func NewHapticOverlay() *HapticOverlay {
	return &HapticOverlay{
		profile: defaultHapticProfile(),
		sticks:  newStickState(),
	}
}

// StartEvdev finds and reads the DualSense evdev device in a goroutine
func (h *HapticOverlay) StartEvdev() {
	go func() {
		for {
			evPath := findDualSenseEvdev()
			if evPath == "" {
				// Retry periodically
				syscall.Nanosleep(&syscall.Timespec{Sec: 2}, nil)
				continue
			}
			h.readEvdev(evPath)
			// Disconnected, retry
		}
	}()
}

func (h *HapticOverlay) readEvdev(path string) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return
	}
	defer f.Close()

	evSize := int(unsafe.Sizeof(inputEvent{}))
	buf := make([]byte, evSize)

	for {
		n, err := f.Read(buf)
		if err != nil || n < evSize {
			return
		}

		typ := binary.LittleEndian.Uint16(buf[unsafe.Offsetof(inputEvent{}.Type):])
		code := binary.LittleEndian.Uint16(buf[unsafe.Offsetof(inputEvent{}.Code):])
		value := int32(binary.LittleEndian.Uint32(buf[unsafe.Offsetof(inputEvent{}.Value):]))

		var triggerCode uint16
		var pressed bool

		switch {
		case typ == evKey && (value == 1 || value == 0):
			triggerCode = code
			pressed = value == 1
		case typ == evAbs:
			if vbtn, pr, edge := h.sticks.updateStick(code, value); edge {
				triggerCode = vbtn
				pressed = pr
			}
		}

		if triggerCode != 0 {
			if prof, ok := h.profile[triggerCode]; ok {
				p := prof.release
				if pressed {
					p = prof.press
				}
				h.triggerPulse(p)
			}
		}
	}
}

func (h *HapticOverlay) triggerPulse(p pulseType) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pulses = append(h.pulses, activePulse{pulse: p, startIdx: h.sampleNo})
}

// Overlay mixes haptic pulses into the audio buffer (s8 stereo, interleaved).
// Called from the main audio loop after compression.
func (h *HapticOverlay) Overlay(buf []byte) {
	h.mu.Lock()
	startNo := h.sampleNo
	// Generate pulse samples and remove expired pulses
	alive := h.pulses[:0]
	for _, ap := range h.pulses {
		elapsed := float64(startNo-ap.startIdx) / (hapticRate * hapticChannels)
		if elapsed > ap.pulse.decayMs/1000.0*5 { // 5x decay = effectively silent
			continue
		}
		alive = append(alive, ap)
	}
	h.pulses = alive
	pulsesCopy := make([]activePulse, len(alive))
	copy(pulsesCopy, alive)
	h.sampleNo += int64(len(buf))
	h.mu.Unlock()

	if len(pulsesCopy) == 0 {
		return
	}

	for i := range buf {
		sampleIdx := startNo + int64(i)
		var overlay float64
		for _, ap := range pulsesCopy {
			t := float64(sampleIdx-ap.startIdx) / (hapticRate * hapticChannels)
			if t < 0 {
				continue
			}
			decay := math.Exp(-t / (ap.pulse.decayMs / 1000.0))
			overlay += ap.pulse.amplitude * decay * math.Sin(2*math.Pi*ap.pulse.freqHz*t)
		}
		// Mix: add overlay to existing sample
		s := float64(int8(buf[i]))/127.0 + overlay
		if s > 1 {
			s = 1
		} else if s < -1 {
			s = -1
		}
		buf[i] = byte(int8(clampS8(s * 127.0)))
	}
}

// stickState tracks axis edge detection
type stickState struct {
	mu     sync.Mutex
	active map[uint16]bool
}

func newStickState() *stickState {
	return &stickState{active: make(map[uint16]bool)}
}

func (s *stickState) updateStick(axisCode uint16, value int32) (vbtn uint16, pressed bool, edge bool) {
	var negBtn, posBtn uint16
	var center, deadzone int32

	switch axisCode {
	case absHat0X:
		negBtn, posBtn, center, deadzone = vbtnDpadLeft, vbtnDpadRight, 0, 0
	case absHat0Y:
		negBtn, posBtn, center, deadzone = vbtnDpadUp, vbtnDpadDown, 0, 0
	case absX:
		negBtn, posBtn, center, deadzone = vbtnLSLeft, vbtnLSRight, 128, stickDeadzone
	case absY:
		negBtn, posBtn, center, deadzone = vbtnLSUp, vbtnLSDown, 128, stickDeadzone
	case absRX:
		negBtn, posBtn, center, deadzone = vbtnRSLeft, vbtnRSRight, 128, stickDeadzone
	case absRY:
		negBtn, posBtn, center, deadzone = vbtnRSUp, vbtnRSDown, 128, stickDeadzone
	default:
		return 0, false, false
	}

	diff := value - center
	nowNeg := diff < -deadzone
	nowPos := diff > deadzone

	s.mu.Lock()
	defer s.mu.Unlock()

	wasNeg := s.active[negBtn]
	wasPos := s.active[posBtn]
	s.active[negBtn] = nowNeg
	s.active[posBtn] = nowPos

	var siblings [4]uint16
	switch {
	case negBtn >= vbtnDpadLeft && negBtn <= vbtnDpadDown:
		siblings = [4]uint16{vbtnDpadLeft, vbtnDpadRight, vbtnDpadUp, vbtnDpadDown}
	case negBtn >= vbtnLSLeft && negBtn <= vbtnLSDown:
		siblings = [4]uint16{vbtnLSLeft, vbtnLSRight, vbtnLSUp, vbtnLSDown}
	case negBtn >= vbtnRSLeft && negBtn <= vbtnRSDown:
		siblings = [4]uint16{vbtnRSLeft, vbtnRSRight, vbtnRSUp, vbtnRSDown}
	}

	anyActive := false
	for _, btn := range siblings {
		if s.active[btn] {
			anyActive = true
			break
		}
	}

	wasAny := wasNeg || wasPos
	for _, btn := range siblings {
		if btn != negBtn && btn != posBtn && s.active[btn] {
			wasAny = true
			break
		}
	}

	switch {
	case anyActive && !wasAny:
		if nowNeg {
			return negBtn, true, true
		}
		return posBtn, true, true
	case !anyActive && wasAny:
		if wasNeg {
			return negBtn, false, true
		}
		return posBtn, false, true
	}
	return 0, false, false
}

func findDualSenseEvdev() string {
	matches, _ := filepath.Glob("/dev/input/event*")
	for _, path := range matches {
		f, err := os.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
			continue
		}
		name := getEvdevName(f.Fd())
		f.Close()
		if strings.Contains(name, "DualSense") && !strings.Contains(name, "Motion") && !strings.Contains(name, "Touchpad") {
			return path
		}
	}
	return ""
}

func getEvdevName(fd uintptr) string {
	buf := make([]byte, 256)
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(eviocgname), uintptr(unsafe.Pointer(&buf[0])))
	if errno != 0 {
		return ""
	}
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

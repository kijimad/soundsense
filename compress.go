package main

import "math"

// Biquad filter state for one channel
type biquad struct {
	b0, b1, b2, a1, a2 float64
	x1, x2, y1, y2     float64
}

func (bq *biquad) process(x float64) float64 {
	y := bq.b0*x + bq.b1*bq.x1 + bq.b2*bq.x2 - bq.a1*bq.y1 - bq.a2*bq.y2
	bq.x2, bq.x1 = bq.x1, x
	bq.y2, bq.y1 = bq.y1, y
	return y
}

// newBandpass creates a 2nd-order bandpass filter (constant 0dB peak gain).
func newBandpass(fc, q, fs float64) biquad {
	w0 := 2 * math.Pi * fc / fs
	sin0 := math.Sin(w0)
	cos0 := math.Cos(w0)
	alpha := sin0 / (2 * q)
	a0 := 1 + alpha
	return biquad{
		b0: (alpha) / a0,
		b1: 0,
		b2: (-alpha) / a0,
		a1: (-2 * cos0) / a0,
		a2: (1 - alpha) / a0,
	}
}

// newLowShelf creates a low-shelf filter to boost frequencies below fc.
func newLowShelf(fc, gainDB, fs float64) biquad {
	A := math.Pow(10, gainDB/40)
	w0 := 2 * math.Pi * fc / fs
	sin0 := math.Sin(w0)
	cos0 := math.Cos(w0)
	alpha := sin0 / 2 * math.Sqrt(2) // S=1 (slope)
	sqA := math.Sqrt(A)

	a0 := (A + 1) + (A-1)*cos0 + 2*sqA*alpha
	return biquad{
		b0: (A * ((A + 1) - (A-1)*cos0 + 2*sqA*alpha)) / a0,
		b1: (2 * A * ((A - 1) - (A+1)*cos0)) / a0,
		b2: (A * ((A + 1) - (A-1)*cos0 - 2*sqA*alpha)) / a0,
		a1: (-2 * ((A - 1) + (A+1)*cos0)) / a0,
		a2: ((A + 1) + (A-1)*cos0 - 2*sqA*alpha) / a0,
	}
}

// Compressor applies frequency shaping, AGC and soft clipping.
type Compressor struct {
	envelope float64 // current envelope level (0..1)
	gateGain float64 // noise gate multiplier (0..1)
	// Per-channel biquad filters: low-shelf boost + high-cut
	loShelf [2]biquad // boost bass
	hiCut   [2]biquad // attenuate harsh highs
}

const (
	targetRMS   = 0.6   // target output level (0..1 range, where 1 = ±127)
	minGain     = 1.5   // minimum gain multiplier
	maxGain     = 12.0  // maximum gain multiplier
	attackCoef  = 0.3   // fast attack for envelope follower
	releaseCoef = 0.005 // slow release

	// Frequency shaping for haptic actuator response
	shelfFreq = 250.0 // low-shelf center frequency (Hz)
	shelfGain = 9.0   // bass boost (dB)
	hiCutFreq = 900.0 // high-cut center frequency (Hz)
	hiCutQ    = 0.7   // high-cut Q (gentle rolloff)

	// Noise gate: below this RMS, fade output to silence
	gateThreshold = 0.005
	gateRelease   = 0.03 // how fast gate closes
	gateAttack    = 0.5  // how fast gate opens
)

func NewCompressor() *Compressor {
	c := &Compressor{envelope: 0.01, gateGain: 0}
	for ch := range 2 {
		c.loShelf[ch] = newLowShelf(shelfFreq, shelfGain, hapticRate)
		c.hiCut[ch] = newBandpass(hiCutFreq, hiCutQ, hapticRate)
	}
	return c
}

// Process applies bass emphasis, AGC and soft clipping to s8 stereo audio in-place.
func (c *Compressor) Process(buf []byte) {
	n := len(buf)

	// Pass 1: frequency shaping (stereo interleaved: L,R,L,R,...)
	// Low-shelf boosts bass, then add bandpass-filtered mids for body
	for i := 0; i < n; i++ {
		ch := i & 1
		s := float64(int8(buf[i])) / 127.0
		// Bass boost via low-shelf
		s = c.loShelf[ch].process(s)
		// Add mid-frequency body via bandpass
		s = s + c.hiCut[ch].process(s)*0.5
		buf[i] = byte(int8(clampS8(s * 127.0)))
	}

	// Pass 2: measure RMS for AGC
	var sumSq float64
	for _, b := range buf {
		s := float64(int8(b)) / 127.0
		sumSq += s * s
	}
	rms := math.Sqrt(sumSq / float64(n))

	// Update envelope (fast attack, slow release)
	if rms > c.envelope {
		c.envelope += attackCoef * (rms - c.envelope)
	} else {
		c.envelope += releaseCoef * (rms - c.envelope)
	}
	if c.envelope < 0.001 {
		c.envelope = 0.001
	}

	// Compute gain to reach target level
	gain := targetRMS / c.envelope
	if gain < minGain {
		gain = minGain
	}
	if gain > maxGain {
		gain = maxGain
	}

	// Noise gate: smoothly mute when signal is below threshold
	if rms > gateThreshold {
		c.gateGain += gateAttack * (1 - c.gateGain)
	} else {
		c.gateGain += gateRelease * (0 - c.gateGain)
	}
	if c.gateGain > 1 {
		c.gateGain = 1
	}
	if c.gateGain < 0.001 {
		c.gateGain = 0
	}

	// Pass 3: apply gain + gate + soft clip (tanh)
	totalGain := gain * c.gateGain
	for i, b := range buf {
		s := float64(int8(b)) / 127.0 * totalGain
		s = math.Tanh(s)
		buf[i] = byte(int8(clampS8(s * 127.0)))
	}
}

func clampS8(v float64) int {
	i := int(v)
	if i > 127 {
		return 127
	}
	if i < -128 {
		return -128
	}
	return i
}

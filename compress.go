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
	envelope float64
	gateGain float64
	loShelf  [2]biquad
	hiCut    [2]biquad
}

const (
	targetRMS   = 0.4
	minGain     = 1.5
	maxGain     = 8.0
	attackCoef  = 0.3
	releaseCoef = 0.005

	shelfFreq = 250.0
	shelfGain = 5.0
	hiCutFreq = 900.0
	hiCutQ    = 0.7

	gateThreshold = 0.005
	gateRelease   = 0.03
	gateAttack    = 0.5

	outputLimit = 0.85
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

	// Pass 1: frequency shaping
	for i := range n {
		ch := i & 1
		s := float64(int8(buf[i])) / 127.0
		s = c.loShelf[ch].process(s)
		s = s + c.hiCut[ch].process(s)*0.5
		buf[i] = byte(int8(clampS8(s * 127.0)))
	}

	// Pass 2: measure RMS
	var sumSq float64
	for _, b := range buf {
		s := float64(int8(b)) / 127.0
		sumSq += s * s
	}
	rms := math.Sqrt(sumSq / float64(n))

	// Envelope follower
	if rms > c.envelope {
		c.envelope += attackCoef * (rms - c.envelope)
	} else {
		c.envelope += releaseCoef * (rms - c.envelope)
	}
	if c.envelope < 0.001 {
		c.envelope = 0.001
	}

	// AGC gain
	gain := targetRMS / c.envelope
	if gain < minGain {
		gain = minGain
	}
	if gain > maxGain {
		gain = maxGain
	}

	// Noise gate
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

	// Pass 3: apply gain + gate + soft clip (tanh) + output limit
	totalGain := gain * c.gateGain
	for i, b := range buf {
		s := float64(int8(b)) / 127.0 * totalGain
		s = math.Tanh(s)
		if s > outputLimit {
			s = outputLimit
		} else if s < -outputLimit {
			s = -outputLimit
		}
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

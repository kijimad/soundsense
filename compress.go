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

// Linkwitz-Riley 2nd-order lowpass (cascaded = LR4, but we use single 2nd-order for simplicity)
func newLowpass(fc, fs float64) biquad {
	w0 := 2 * math.Pi * fc / fs
	sin0 := math.Sin(w0)
	cos0 := math.Cos(w0)
	alpha := sin0 / (2 * 0.707) // Q = 0.707 for Butterworth
	a0 := 1 + alpha
	return biquad{
		b0: ((1 - cos0) / 2) / a0,
		b1: (1 - cos0) / a0,
		b2: ((1 - cos0) / 2) / a0,
		a1: (-2 * cos0) / a0,
		a2: (1 - alpha) / a0,
	}
}

// 2nd-order highpass
func newHighpass(fc, fs float64) biquad {
	w0 := 2 * math.Pi * fc / fs
	sin0 := math.Sin(w0)
	cos0 := math.Cos(w0)
	alpha := sin0 / (2 * 0.707)
	a0 := 1 + alpha
	return biquad{
		b0: ((1 + cos0) / 2) / a0,
		b1: (-(1 + cos0)) / a0,
		b2: ((1 + cos0) / 2) / a0,
		a1: (-2 * cos0) / a0,
		a2: (1 - alpha) / a0,
	}
}

// bandAGC holds per-band AGC state
type bandAGC struct {
	envelope float64
	target   float64
	minGain  float64
	maxGain  float64
	attack   float64
	release  float64
}

func (a *bandAGC) computeGain(rms float64) float64 {
	if rms > a.envelope {
		a.envelope += a.attack * (rms - a.envelope)
	} else {
		a.envelope += a.release * (rms - a.envelope)
	}
	if a.envelope < 0.001 {
		a.envelope = 0.001
	}
	gain := a.target / a.envelope
	if gain < a.minGain {
		gain = a.minGain
	}
	if gain > a.maxGain {
		gain = a.maxGain
	}
	return gain
}

// band holds crossover filters and AGC for one frequency band (stereo)
type band struct {
	// Crossover filters per channel
	lo [2]biquad // lowpass (used for low/mid bands)
	hi [2]biquad // highpass (used for mid/high bands)
	agc bandAGC
}

const (
	numBands = 3

	// Crossover frequencies
	xover1 = 250.0  // low/mid split
	xover2 = 800.0  // mid/high split

	// Output limiting
	outputLimit = 0.85

	// Noise gate
	gateThreshold = 0.005
	gateRelease   = 0.03
	gateAttack    = 0.5
)

// Compressor applies multiband compression with per-band AGC.
type Compressor struct {
	bands    [numBands]band
	gateGain float64
	// Pre-allocated work buffers (avoid GC pressure)
	bandBuf [numBands][samplesPerReport]float64
}

func NewCompressor() *Compressor {
	c := &Compressor{gateGain: 0}

	// Band 0: Low (0 - 250 Hz) — strongest boost for haptic bass
	for ch := range 2 {
		c.bands[0].lo[ch] = newLowpass(xover1, hapticRate)
	}
	c.bands[0].agc = bandAGC{
		envelope: 0.01,
		target:   0.55,
		minGain:  1.5,
		maxGain:  14.0,
		attack:   0.3,
		release:  0.005,
	}

	// Band 1: Mid (250 - 800 Hz) — body/impact
	for ch := range 2 {
		c.bands[1].hi[ch] = newHighpass(xover1, hapticRate)
		c.bands[1].lo[ch] = newLowpass(xover2, hapticRate)
	}
	c.bands[1].agc = bandAGC{
		envelope: 0.01,
		target:   0.45,
		minGain:  1.5,
		maxGain:  10.0,
		attack:   0.3,
		release:  0.008,
	}

	// Band 2: High (800 - 1500 Hz) — texture/detail
	for ch := range 2 {
		c.bands[2].hi[ch] = newHighpass(xover2, hapticRate)
	}
	c.bands[2].agc = bandAGC{
		envelope: 0.01,
		target:   0.35,
		minGain:  1.0,
		maxGain:  8.0,
		attack:   0.25,
		release:  0.01,
	}

	return c
}

// Process applies multiband compression to s8 stereo audio in-place.
func (c *Compressor) Process(buf []byte) {
	n := len(buf)

	// Single pass: convert s8→float, split into 3 bands, measure input RMS
	var inputSumSq float64
	var bandSumSq [numBands]float64

	for i := range n {
		ch := i & 1
		s := float64(int8(buf[i])) / 127.0
		inputSumSq += s * s

		lo := c.bands[0].lo[ch].process(s)
		mid := c.bands[1].lo[ch].process(c.bands[1].hi[ch].process(s))
		hi := c.bands[2].hi[ch].process(s)

		c.bandBuf[0][i] = lo
		c.bandBuf[1][i] = mid
		c.bandBuf[2][i] = hi

		bandSumSq[0] += lo * lo
		bandSumSq[1] += mid * mid
		bandSumSq[2] += hi * hi
	}

	// Per-band AGC
	fn := float64(n)
	gains := [numBands]float64{}
	for b := range numBands {
		gains[b] = c.bands[b].agc.computeGain(math.Sqrt(bandSumSq[b] / fn))
	}

	// Noise gate (based on input RMS)
	rms := math.Sqrt(inputSumSq / fn)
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

	// Single output pass: apply per-band gain + tanh, sum, gate, limit, convert to s8
	gate := c.gateGain
	for i := range n {
		s := math.Tanh(c.bandBuf[0][i]*gains[0]) +
			math.Tanh(c.bandBuf[1][i]*gains[1]) +
			math.Tanh(c.bandBuf[2][i]*gains[2])
		s *= gate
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

package callaudio

import (
	"bufio"
	"encoding/binary"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"github.com/purpshell/meowcaller"
)

const (
	frameSamples = meowcaller.FrameSamples // 60 ms at 16 kHz
	sampleRate   = meowcaller.SampleRate

	// micPrefill is how much browser audio we buffer before feeding the call, and
	// micMaxBuffered caps the buffer so latency cannot creep up when clocks drift.
	micPrefill     = frameSamples + sampleRate/50 // 80 ms
	micMaxBuffered = sampleRate * 3 / 10          // 300 ms
	micTrimTo      = sampleRate * 12 / 100        // 120 ms
)

// micSource is the meowcaller AudioSource fed by the browser microphone. meowcaller's
// send loop pulls one 60 ms frame per tick and never blocks, so the source runs a small
// jitter buffer: it waits for a prefill, answers silence on underrun, and drops the
// oldest audio when the buffer grows past micMaxBuffered.
type micSource struct {
	mu       sync.Mutex
	buf      []float32
	primed   bool
	onFrame  func([]float32) // what is actually sent to WhatsApp (recorder left channel)
	closed   atomic.Bool
	pushed   atomic.Uint64 // samples received from the browser
	sent     atomic.Uint64 // frames sent with browser audio
	silent   atomic.Uint64 // frames sent as silence (underrun / no browser yet)
	dropped  atomic.Uint64 // samples dropped to cap latency
	underrun atomic.Uint64
}

func newMicSource(onFrame func([]float32)) *micSource {
	return &micSource{onFrame: onFrame}
}

// Push appends decoded 16 kHz mono browser samples.
func (m *micSource) Push(samples []float32) {
	if m.closed.Load() {
		return
	}
	m.pushed.Add(uint64(len(samples)))
	m.mu.Lock()
	m.buf = append(m.buf, samples...)
	if len(m.buf) > micMaxBuffered {
		drop := len(m.buf) - micTrimTo
		m.buf = append(m.buf[:0], m.buf[drop:]...)
		m.dropped.Add(uint64(drop))
	}
	m.mu.Unlock()
}

func (m *micSource) Buffered() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.buf)
}

// ReadFrame implements meowcaller.AudioSource. It never returns io.EOF while the call
// lives, so the Player keeps pulling for the whole call.
func (m *micSource) ReadFrame() ([]float32, error) {
	if m.closed.Load() {
		return nil, io.EOF
	}
	frame := make([]float32, frameSamples)
	m.mu.Lock()
	if !m.primed && len(m.buf) >= micPrefill {
		m.primed = true
	}
	if m.primed && len(m.buf) >= frameSamples {
		copy(frame, m.buf[:frameSamples])
		m.buf = append(m.buf[:0], m.buf[frameSamples:]...)
		m.mu.Unlock()
		m.sent.Add(1)
	} else {
		if m.primed {
			m.primed = false
			m.underrun.Add(1)
		}
		m.mu.Unlock()
		m.silent.Add(1)
	}
	if m.onFrame != nil {
		m.onFrame(frame)
	}
	return frame, nil
}

func (m *micSource) Close() error {
	m.closed.Store(true)
	return nil
}

// peerSink receives the lead's decoded audio from meowcaller and fans it out to the
// browser bridge and the recorder.
type peerSink struct {
	mu       sync.Mutex
	toWebRTC func([]float32)
	onFrame  func([]float32)
	frames   atomic.Uint64
	onClose  func()
	closed   atomic.Bool
}

func (p *peerSink) setBrowser(fn func([]float32)) {
	p.mu.Lock()
	p.toWebRTC = fn
	p.mu.Unlock()
}

func (p *peerSink) WriteFrame(frame []float32) error {
	p.frames.Add(1)
	if p.onFrame != nil {
		p.onFrame(frame)
	}
	p.mu.Lock()
	fn := p.toWebRTC
	p.mu.Unlock()
	if fn != nil {
		fn(frame)
	}
	return nil
}

func (p *peerSink) Close() error {
	if p.closed.CompareAndSwap(false, true) && p.onClose != nil {
		p.onClose()
	}
	return nil
}

// stereoRecorder writes a 16 kHz, 16-bit, 2-channel WAV: left = seller (browser mic,
// exactly what was sent to WhatsApp), right = lead (decoded WhatsApp audio). Both sides
// arrive in 60 ms frames from independent goroutines; frames are paired in order, and a
// side that runs more than maxSkew frames ahead is written against silence so a muted
// or silent peer cannot stall the file.
type stereoRecorder struct {
	mu      sync.Mutex
	f       *os.File
	w       *bufio.Writer
	left    [][]float32
	right   [][]float32
	dataLen uint32
	closed  bool
}

const maxSkewFrames = 8 // 480 ms

func newStereoRecorder(path string) (*stereoRecorder, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	r := &stereoRecorder{f: f, w: bufio.NewWriterSize(f, 64*1024)}
	if _, err := r.w.Write(wavHeader(2, 0)); err != nil {
		f.Close()
		return nil, err
	}
	return r, nil
}

func (r *stereoRecorder) Left(frame []float32)  { r.push(frame, true) }
func (r *stereoRecorder) Right(frame []float32) { r.push(frame, false) }

func (r *stereoRecorder) push(frame []float32, left bool) {
	cp := append([]float32(nil), frame...)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if left {
		r.left = append(r.left, cp)
	} else {
		r.right = append(r.right, cp)
	}
	r.drainLocked(false)
}

func (r *stereoRecorder) drainLocked(all bool) {
	for {
		var l, rt []float32
		switch {
		case len(r.left) > 0 && len(r.right) > 0:
			l, rt = r.left[0], r.right[0]
			r.left, r.right = r.left[1:], r.right[1:]
		case len(r.left) > maxSkewFrames || (all && len(r.left) > 0):
			l = r.left[0]
			r.left = r.left[1:]
		case len(r.right) > maxSkewFrames || (all && len(r.right) > 0):
			rt = r.right[0]
			r.right = r.right[1:]
		default:
			return
		}
		r.writePair(l, rt)
	}
}

func (r *stereoRecorder) writePair(l, rt []float32) {
	var b [4]byte
	for i := 0; i < frameSamples; i++ {
		var ls, rs float32
		if i < len(l) {
			ls = l[i]
		}
		if i < len(rt) {
			rs = rt[i]
		}
		binary.LittleEndian.PutUint16(b[0:2], uint16(floatToS16(ls)))
		binary.LittleEndian.PutUint16(b[2:4], uint16(floatToS16(rs)))
		_, _ = r.w.Write(b[:])
	}
	r.dataLen += frameSamples * 4
}

// Close flushes pending frames and finalizes the WAV header sizes.
func (r *stereoRecorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.drainLocked(true)
	r.closed = true
	if err := r.w.Flush(); err != nil {
		r.f.Close()
		return err
	}
	if _, err := r.f.WriteAt(wavHeader(2, r.dataLen), 0); err != nil {
		r.f.Close()
		return err
	}
	return r.f.Close()
}

func wavHeader(channels uint16, dataLen uint32) []byte {
	h := make([]byte, 44)
	copy(h[0:4], "RIFF")
	binary.LittleEndian.PutUint32(h[4:8], 36+dataLen)
	copy(h[8:12], "WAVE")
	copy(h[12:16], "fmt ")
	binary.LittleEndian.PutUint32(h[16:20], 16)
	binary.LittleEndian.PutUint16(h[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(h[22:24], channels)
	binary.LittleEndian.PutUint32(h[24:28], sampleRate)
	binary.LittleEndian.PutUint32(h[28:32], sampleRate*uint32(channels)*2)
	binary.LittleEndian.PutUint16(h[32:34], channels*2)
	binary.LittleEndian.PutUint16(h[34:36], 16)
	copy(h[36:40], "data")
	binary.LittleEndian.PutUint32(h[40:44], dataLen)
	return h
}

func floatToS16(v float32) int16 {
	if v > 1 {
		v = 1
	} else if v < -1 {
		v = -1
	}
	return int16(v * 32767)
}

func s16ToFloat(v int16) float32 { return float32(v) / 32768 }

// WriteMonoMix converts a stereo recording produced by stereoRecorder into a mono
// mix (average of both channels) WAV written to w.
func WriteMonoMix(w io.Writer, stereoPath string) error {
	f, err := os.Open(stereoPath)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() < 44 {
		return io.ErrUnexpectedEOF
	}
	frames := uint32((st.Size() - 44) / 4)
	bw := bufio.NewWriterSize(w, 64*1024)
	if _, err := bw.Write(wavHeader(1, frames*2)); err != nil {
		return err
	}
	if _, err := f.Seek(44, io.SeekStart); err != nil {
		return err
	}
	br := bufio.NewReaderSize(f, 64*1024)
	var in [4]byte
	var out [2]byte
	for i := uint32(0); i < frames; i++ {
		if _, err := io.ReadFull(br, in[:]); err != nil {
			return err
		}
		l := int32(int16(binary.LittleEndian.Uint16(in[0:2])))
		r := int32(int16(binary.LittleEndian.Uint16(in[2:4])))
		binary.LittleEndian.PutUint16(out[:], uint16(int16((l+r)/2)))
		if _, err := bw.Write(out[:]); err != nil {
			return err
		}
	}
	return bw.Flush()
}

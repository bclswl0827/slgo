package handlers

import (
	"errors"
	"fmt"
	"time"

	"github.com/bclswl0827/mseedio"
)

const frameSize = 520
const batchSize = (64 << 10) / frameSize * frameSize

// A nil client collects the output of SendSeedLinkPacket without flushing.
type frameWriter struct {
	client  *SeedLinkClient
	started bool
	seq     int64
	buf     []byte
}

func (w *frameWriter) appendRecord(record []byte) error {
	const hex = "0123456789ABCDEF"
	w.buf = append(w.buf, 'S', 'L')
	for shift := 20; shift >= 0; shift -= 4 {
		w.buf = append(w.buf, hex[(w.seq>>shift)&15])
	}
	w.buf = append(w.buf, record...)
	w.seq++
	if w.client != nil && len(w.buf) >= batchSize {
		return w.flush()
	}
	return nil
}

func (w *frameWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	w.started = true
	if _, err := w.client.write(w.buf, true); err != nil {
		return err
	}
	w.client.SetSequence(w.seq)
	w.buf = w.buf[:0]
	return nil
}

func SendSeedLinkPacket(station, location, network string, dataType int, sequence int64, data SeedLinkDataPacket) (newSequence int64, packetBuf []byte, err error) {
	w := frameWriter{seq: sequence, buf: make([]byte, 0, (len(data.DataArr)+CHUNK_SIZE-1)/CHUNK_SIZE*frameSize)}
	_, err = w.encode(station, location, network, dataType, data, time.UnixMilli(data.Timestamp).UTC())
	if err != nil {
		return sequence, nil, err
	}
	return w.seq, w.buf, nil
}

// sampleTime keeps the sample index calculation consistent for packet writing
// and for trimming overlapping records at a stream boundary.
func sampleTime(start time.Time, sampleCount, sampleRate int) time.Time {
	return start.Add(time.Duration(sampleCount/sampleRate)*time.Second +
		time.Duration(sampleCount%sampleRate)*time.Second/time.Duration(sampleRate))
}

// halfSamplePeriod is the timing tolerance within which adjacent records are
// treated as continuous rather than overlapping.
func halfSamplePeriod(sampleRate int) time.Duration {
	return time.Second / time.Duration(sampleRate) / 2
}

// MiniSEED fixed headers store time in 100-microsecond units. Round forward so
// a later chunk cannot be encoded as starting before the preceding chunk ends.
func miniSeedStartTime(t time.Time) time.Time {
	start := t.Truncate(100 * time.Microsecond)
	if start.Before(t) {
		start = start.Add(100 * time.Microsecond)
	}
	return start
}

func (w *frameWriter) encode(station, location, network string, dataType int, data SeedLinkDataPacket, startTime time.Time) (endTime time.Time, err error) {
	if w.seq < 0 {
		return time.Time{}, errors.New("sequence number must not be negative")
	}
	if data.SampleRate <= 0 {
		return time.Time{}, errors.New("sample rate must be greater than zero")
	}
	if len(data.DataArr) == 0 {
		return time.Time{}, errors.New("data packet contains no samples")
	}
	if data.Channel == "" {
		return time.Time{}, errors.New("channel code is empty")
	}
	for offset := 0; offset < len(data.DataArr); offset += CHUNK_SIZE {
		c := data.DataArr[offset:]
		if len(c) > CHUNK_SIZE {
			c = c[:CHUNK_SIZE]
		}
		var digits [6]byte
		seq := w.seq
		for i := 5; i >= 0; i-- {
			digits[i] = byte(seq%10) + '0'
			seq /= 10
		}
		var miniseed mseedio.MiniSeedData
		miniseed.Init(dataType, mseedio.MSBFIRST)

		chunkStart := miniSeedStartTime(sampleTime(startTime, offset, data.SampleRate))
		err := miniseed.Append(c, &mseedio.AppendOptions{
			ChannelCode:    data.Channel,
			StationCode:    station,
			LocationCode:   location,
			NetworkCode:    network,
			SampleRate:     float64(data.SampleRate),
			SequenceNumber: string(digits[:]),
			StartTime:      chunkStart,
		})
		if err != nil {
			return time.Time{}, err
		}

		// Force 512-byte record
		for i := 0; i < len(miniseed.Series); i++ {
			miniseed.Series[i].BlocketteSection.RecordLength = 9
		}
		slData, err := miniseed.Encode(mseedio.OVERWRITE, mseedio.MSBFIRST)
		if err != nil {
			return time.Time{}, err
		}

		if len(slData) != 512 {
			return time.Time{}, fmt.Errorf("encoded miniSEED record has length %d, want 512", len(slData))
		}

		if err := w.appendRecord(slData); err != nil {
			return time.Time{}, err
		}
		endTime = sampleTime(chunkStart, len(c), data.SampleRate)
	}
	return endTime, nil
}

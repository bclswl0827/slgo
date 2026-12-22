package handlers

import (
	"encoding/binary"
	"errors"
	"sort"
	"time"

	"github.com/bclswl0827/mseedio"
)

// delivery is owned by END until the live queue is drained, then by the
// serialized subscription callbacks. through tracks exclusive per-channel ends.
type delivery struct {
	client   *SeedLinkClient
	writer   frameWriter
	dataType int
	through  map[string]time.Time
	end      time.Time
}

func (d *delivery) packet(p SeedLinkDataPacket) error {
	return d.samples(p, time.UnixMilli(p.Timestamp).UTC())
}

func (d *delivery) samples(p SeedLinkDataPacket, start time.Time) error {
	c := d.client
	if p.SampleRate > 0 && len(p.DataArr) > 0 {
		prev, sent := d.through[p.Channel]
		if prev.Before(c.StartTime) {
			prev, sent = c.StartTime, false
		}
		if prev.After(start) {
			overlap := prev.Sub(start)
			// Millisecond timestamps may round a contiguous record backwards. A
			// slightly fast sampling clock must not accumulate drift across packets.
			if sent && overlap < time.Millisecond && p.SampleRate < 1000 {
				start = prev
			} else if !sent || overlap >= halfSamplePeriod(p.SampleRate) {
				skip := sort.Search(len(p.DataArr), func(i int) bool { return !sampleTime(start, i, p.SampleRate).Before(prev) })
				if skip == len(p.DataArr) {
					return nil
				}
				start = sampleTime(start, skip, p.SampleRate)
				p.DataArr = p.DataArr[skip:]
			}
		}
		if !d.end.IsZero() && sampleTime(start, len(p.DataArr)-1, p.SampleRate).Compare(d.end) >= 0 {
			keep := sort.Search(len(p.DataArr), func(i int) bool { return !sampleTime(start, i, p.SampleRate).Before(d.end) })
			if keep == 0 {
				return nil
			}
			p.DataArr = p.DataArr[:keep]
		}
	}
	end, err := d.writer.encode(c.Station, locationOf(c, p.Channel), c.Network, d.dataType, p, start)
	if err == nil {
		d.through[p.Channel] = end
	}
	return err
}

var errRecord = errors.New("slgo: invalid or unsupported MiniSEED record")

// record leaves the original MiniSEED sequence intact for complete records.
// Only boundary, overlap and transcoding cases pay for decoding the samples.
func (d *delivery) record(r *SeedLinkRecord) error {
	if r.Channel == "" || !r.StartTime.Before(r.EndTime) {
		return errRecord
	}
	prev := d.through[r.Channel]
	if prev.Before(d.client.StartTime) {
		prev = d.client.StartTime
	}
	if !r.EndTime.After(prev) || (!d.end.IsZero() && !r.StartTime.Before(d.end)) {
		return nil
	}
	b := r.Record[:]
	u16 := func(i int) int { return int(binary.BigEndian.Uint16(b[i:])) }
	off := u16(44)
	block := u16(46)
	if off < 56 || off >= len(b) || block < 48 || block+8 > off {
		return errRecord
	}
	// The optional timing blockette may precede the data-only blockette.
	if u16(block) == 1001 {
		block = u16(block + 2)
	}
	if block < 48 || block+8 > off || u16(block) != 1000 || b[block+6] != 9 || b[block+5] > 1 {
		return errRecord
	}
	enc := int(b[block+4])
	count := u16(30)
	factor, mult := int(int16(u16(32))), int(int16(u16(34)))
	if count == 0 || factor <= 0 || mult <= 0 || factor*mult > 32767 {
		return errRecord
	}
	switch enc {
	case mseedio.INT32:
		if count*4 > len(b)-off {
			return errRecord
		}
	case mseedio.STEIM1, mseedio.STEIM2:
		if off%64 != 0 || count > 7*(len(b)-off)/4 {
			return errRecord
		}
	default:
		return errRecord
	}
	if enc == d.dataType && !r.StartTime.Before(prev) && (d.end.IsZero() || !r.EndTime.After(d.end)) {
		if err := d.writer.appendRecord(b); err != nil {
			return err
		}
		d.through[r.Channel] = r.EndTime
		return nil
	}
	// Parse retains RawData. Copy only on the slow path so the full record
	// does not escape to the heap for every passthrough frame.
	var data mseedio.DataSection
	if err := data.Parse(append([]byte(nil), b[off:]...), count, 1000, enc, int(b[block+5])); err != nil {
		return err
	}
	if len(data.Decoded) != count {
		return errRecord
	}
	samples := make([]int32, count)
	for i, x := range data.Decoded {
		samples[i] = x.(int32)
	}
	return d.samples(SeedLinkDataPacket{Channel: r.Channel, SampleRate: factor * mult, DataArr: samples}, r.StartTime.UTC())
}

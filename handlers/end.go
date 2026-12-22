package handlers

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"sync"
	"time"
)

type END struct{ DataType int }

var ErrPendingOverflow = errors.New("slgo: pending live data limit exceeded")

// liveQueue protects the transition to live delivery. While catching up, only
// the END goroutine writes; publishers never wait for history I/O.
type liveQueue struct {
	sync.Mutex
	pending       []SeedLinkDataPacket
	dirty         bool
	bytes, limit  int
	ready, failed bool
}

var packetBytes = int(reflect.TypeOf(SeedLinkDataPacket{}).Size())

func (q *liveQueue) push(p SeedLinkDataPacket) bool {
	size := packetBytes + 4*len(p.DataArr)
	if q.limit > 0 && size > q.limit-q.bytes {
		return false
	}
	p.DataArr = append([]int32(nil), p.DataArr...)
	if n := len(q.pending); n > 0 && q.pending[n-1].Timestamp > p.Timestamp {
		q.dirty = true
	}
	q.pending = append(q.pending, p)
	q.bytes += size
	return true
}

func ordered(p []SeedLinkDataPacket) []SeedLinkDataPacket {
	less := func(i, j int) bool { return p[i].Timestamp < p[j].Timestamp }
	if !sort.SliceIsSorted(p, less) {
		p = append([]SeedLinkDataPacket(nil), p...)
		sort.SliceStable(p, less)
	}
	return p
}

// takeBefore releases only packets preceding the next history record, so
// packets arriving between provider batches also participate in the merge.
// A zero cutoff drains the queue and switches to live mode once empty.
func (q *liveQueue) takeBefore(at time.Time) []SeedLinkDataPacket {
	q.Lock()
	defer q.Unlock()
	if len(q.pending) == 0 {
		if at.IsZero() && !q.failed {
			q.ready = true
		}
		return nil
	}
	if q.dirty {
		sort.SliceStable(q.pending, func(i, j int) bool { return q.pending[i].Timestamp < q.pending[j].Timestamp })
		q.dirty = false
	}
	n := 0
	for n < len(q.pending) && (at.IsZero() || time.UnixMilli(q.pending[n].Timestamp).Before(at)) {
		q.bytes -= packetBytes + 4*len(q.pending[n].DataArr)
		n++
	}
	p := q.pending[:n:n]
	q.pending = q.pending[n:]
	if len(q.pending) == 0 {
		q.pending = nil
	}
	return p
}

func (e *END) Callback(c *SeedLinkClient, provider SeedLinkProvider, consumer SeedLinkConsumer, args ...string) error {
	parent := c.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if err := resolveSelection(c, provider); err != nil {
		_, _ = c.Write([]byte(RES_ERR))
		return err
	}
	id := c.RemoteAddr().String()
	q := liveQueue{limit: c.StreamOptions.MaxPendingBytes}
	if q.limit == 0 {
		q.limit = 16 << 20
	}
	d := delivery{
		client: c, dataType: e.DataType, through: make(map[string]time.Time),
		writer: frameWriter{client: c, seq: c.GetSequence()},
	}
	if !c.EndTime.IsZero() && !c.EndTime.After(provider.GetCurrentTime()) {
		d.end = c.EndTime
	}
	if !c.StartTime.IsZero() {
		d.writer.buf = make([]byte, 0, batchSize)
	}
	if d.end.IsZero() {
		// Subscribe before taking the cutoff, so no live packet falls in the gap.
		err := consumer.Subscribe(id, c.Channels, func(p SeedLinkDataPacket) {
			q.Lock()
			if q.failed || parent.Err() != nil {
				q.Unlock()
				return
			}
			if !q.ready {
				if q.push(p) {
					q.Unlock()
					return
				}
				cancel()
			} else if d.packet(p) == nil && d.writer.flush() == nil {
				q.Unlock()
				return
			}
			q.failed = true
			q.Unlock()
			_ = c.Close()
		})
		if err != nil {
			_, _ = c.Write([]byte(RES_ERR))
			return err
		}
		c.Streaming = true
	}
	err := d.history(ctx, provider, &q)
	for err == nil {
		if err = ctx.Err(); err != nil {
			break
		}
		if err = d.writer.flush(); err != nil {
			break
		}
		pending := q.takeBefore(time.Time{})
		if len(pending) == 0 {
			break
		}
		for _, p := range pending {
			if err = d.packet(p); err != nil {
				break
			}
		}
	}
	if err != nil || ctx.Err() != nil {
		q.Lock()
		overflow := q.failed
		q.failed = true
		q.Unlock()
		if c.Streaming {
			_ = consumer.Unsubscribe(id)
			c.Streaming = false
		}
		if overflow {
			return ErrPendingOverflow
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !d.writer.started {
			_, _ = c.Write([]byte(RES_ERR))
		}
		return err
	}
	if !d.end.IsZero() {
		if _, err = c.Write([]byte(RES_END)); err != nil {
			return err
		}
		return c.Close()
	}
	return nil
}

func (*END) Fallback(client *SeedLinkClient, provider SeedLinkProvider, consumer SeedLinkConsumer, args ...string) {
	_ = client.Close()
}

// history merges queued live packets preceding the next ordered history item.
// Ties favor history. Later arrivals are drained before enabling live writes.
func (d *delivery) history(ctx context.Context, provider SeedLinkProvider, q *liveQueue) error {
	c := d.client
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.StartTime.IsZero() {
		return nil
	}
	end := c.EndTime
	if end.IsZero() {
		end = provider.GetCurrentTime()
	}
	// Delivery failures are always fatal. Provider failures are tolerated for
	// the implicit DATA window: it only bridges negotiation latency, and live
	// data must not depend on the history backend being available.
	var deliveryErr error
	deliver := func(err error) error {
		if err != nil && deliveryErr == nil {
			deliveryErr = err
		}
		return err
	}
	var last time.Time
	before := func(at time.Time) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if at.Before(last) {
			return errors.New("slgo: history not in timestamp order")
		}
		last = at
		if c.Streaming {
			pending := q.takeBefore(at)
			for i, p := range pending {
				if err := d.packet(p); err != nil {
					return deliver(err)
				}
				pending[i] = SeedLinkDataPacket{}
			}
		}
		return nil
	}
	batch := func(items []SeedLinkDataPacket) error {
		for _, p := range items {
			if err := before(time.UnixMilli(p.Timestamp)); err != nil {
				return err
			}
			if err := d.packet(p); err != nil {
				return deliver(err)
			}
		}
		return nil
	}
	var err error
	switch p := provider.(type) {
	case SeedLinkRecordProvider:
		err = p.StreamRecords(ctx, c.StartTime, end, c.Channels, func(r SeedLinkRecord) error {
			if err := before(r.StartTime); err != nil {
				return err
			}
			return deliver(d.record(&r))
		})
	case SeedLinkHistoryStreamer:
		err = p.StreamHistory(ctx, c.StartTime, end, c.Channels, func(items []SeedLinkDataPacket) error {
			if err := batch(items); err != nil {
				return err
			}
			return deliver(d.writer.flush())
		})
	default:
		var items []SeedLinkDataPacket
		items, err = provider.QueryHistory(c.StartTime, end, c.Channels)
		if err == nil && ctx.Err() == nil {
			err = batch(ordered(items))
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if deliveryErr != nil {
		return deliveryErr
	}
	if err != nil && c.implicitStart && c.Streaming {
		return nil
	}
	return err
}

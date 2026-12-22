package handlers

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/bclswl0827/mseedio"
)

var epoch = time.Date(2024, 1, 2, 3, 0, 0, 0, time.UTC)

func historyClient(conn net.Conn) *SeedLinkClient {
	return &SeedLinkClient{Conn: conn, Station: "STA", Network: "NW", Location: "00", StartTime: epoch, EndTime: epoch.Add(time.Hour)}
}

type streamingProvider struct {
	testProvider
	run func(context.Context, func([]SeedLinkDataPacket) error) error
}

func (p streamingProvider) StreamHistory(ctx context.Context, _, _ time.Time, _ []SeedLinkChannel, yield func([]SeedLinkDataPacket) error) error {
	return p.run(ctx, yield)
}

type recordProvider struct {
	streamingProvider
	records []SeedLinkRecord
}

func (p recordProvider) StreamRecords(ctx context.Context, _, _ time.Time, _ []SeedLinkChannel, yield func(SeedLinkRecord) error) error {
	for _, r := range p.records {
		if err := yield(r); err != nil {
			return err
		}
	}
	return nil
}

func TestHistoryWritesAndHookOwnership(t *testing.T) {
	conn := &memoryConn{}
	c := historyClient(conn)
	var writes [][]byte
	c.SetDataHandler(func(_ *SeedLinkClient, b []byte) { writes = append(writes, b) })
	history := make([]SeedLinkDataPacket, 260)
	for i := range history {
		history[i] = secondPacket(epoch, 259-i)
	}
	if err := (&END{mseedio.INT32}).Callback(c, testProvider{history}, &testConsumer{}); err != nil {
		t.Fatal(err)
	}
	if history[0].Timestamp != epoch.Add(259*time.Second).UnixMilli() {
		t.Fatal("provider slice modified")
	}
	if len(writes) != 4 || len(writes[0]) != batchSize || len(writes[1]) != batchSize || len(writes[2]) != 8*frameSize || string(writes[3]) != "END" {
		t.Fatalf("unexpected batching: %d writes", len(writes))
	}
	if !bytes.Equal(bytes.Join(writes, nil), conn.Bytes()) || c.GetSequence() != 260 {
		t.Fatal("buffer reuse corrupted output or sequence")
	}
	assertSecondRecords(t, conn.Bytes()[:260*520], epoch, 0, 260)
}

func TestStreamingHistoryHandoff(t *testing.T) {
	conn := &memoryConn{}
	c := historyClient(conn)
	c.EndTime = time.Time{}
	var publish func(SeedLinkDataPacket)
	sub := &testConsumer{onSubscribe: func(fn func(SeedLinkDataPacket)) { publish = fn }}
	p := streamingProvider{run: func(ctx context.Context, yield func([]SeedLinkDataPacket) error) error {
		if err := yield([]SeedLinkDataPacket{secondPacket(epoch, 0)}); err != nil {
			return err
		}
		if len(conn.Bytes()) != 520 {
			t.Fatal("first batch not flushed")
		}
		publish(secondPacket(epoch, 2))
		publish(secondPacket(epoch, 1))
		// The second history batch duplicates one queued packet but omits
		// the other. The missing second must be filled before advancing.
		return yield([]SeedLinkDataPacket{secondPacket(epoch, 1), secondPacket(epoch, 3)})
	}}
	if err := (&END{mseedio.INT32}).Callback(c, p, sub); err != nil {
		t.Fatal(err)
	}
	publish(secondPacket(epoch, 4))
	assertSecondRecords(t, conn.Bytes(), epoch, 0, 5)
}

func TestStreamingStopsOnBadOrder(t *testing.T) {
	conn := &memoryConn{}
	p := streamingProvider{run: func(ctx context.Context, yield func([]SeedLinkDataPacket) error) error {
		if err := yield([]SeedLinkDataPacket{secondPacket(epoch, 1)}); err != nil {
			return err
		}
		return yield([]SeedLinkDataPacket{secondPacket(epoch, 0)})
	}}
	if err := (&END{mseedio.INT32}).Callback(historyClient(conn), p, &testConsumer{}); err == nil || len(conn.Bytes()) != 520 {
		t.Fatalf("error %v, sent %d bytes", err, len(conn.Bytes()))
	}
}

func makeRecord(t testing.TB, enc int, at time.Time) SeedLinkRecord {
	p := SeedLinkDataPacket{Timestamp: at.UnixMilli(), SampleRate: 4, Channel: "BHZ", DataArr: []int32{1, 2, 3, 4}}
	_, b, err := SendSeedLinkPacket("STA", "00", "NW", enc, 42, p)
	if err != nil {
		t.Fatal(err)
	}
	r := SeedLinkRecord{StartTime: at, EndTime: at.Add(time.Second), Channel: p.Channel}
	copy(r.Record[:], b[8:])
	return r
}

func TestRecordPassthroughAndClipping(t *testing.T) {
	for _, enc := range []int{mseedio.INT32, mseedio.STEIM1, mseedio.STEIM2} {
		r := makeRecord(t, enc, epoch)
		p := recordProvider{records: []SeedLinkRecord{r, r, makeRecord(t, enc, epoch.Add(time.Second))}}
		conn := &memoryConn{}
		c := historyClient(conn)
		c.EndTime = epoch.Add(1500 * time.Millisecond)
		if err := (&END{enc}).Callback(c, p, &testConsumer{}); err != nil {
			t.Fatal(enc, err)
		}
		b := conn.Bytes()
		if len(b) != 1043 || string(b[:8]) != "SL000000" || !bytes.Equal(b[8:520], r.Record[:]) || string(b[520:528]) != "SL000001" || countSamples(t, b) != 6 {
			t.Fatalf("bad passthrough or end clipping for %d", enc)
		}
		conn = &memoryConn{}
		c = historyClient(conn)
		c.StartTime = epoch.Add(500 * time.Millisecond)
		if err := (&END{mseedio.INT32}).Callback(c, p, &testConsumer{}); err != nil {
			t.Fatal(enc, err)
		}
		if countSamples(t, conn.Bytes()) != 6 || conn.Bytes()[75] != 3 {
			t.Fatalf("bad start clipping for %d", enc)
		}
	}
}

func TestPendingOverflow(t *testing.T) {
	c := historyClient(&memoryConn{})
	c.EndTime = time.Time{}
	c.StreamOptions.MaxPendingBytes = 1
	var publish func(SeedLinkDataPacket)
	sub := &testConsumer{onSubscribe: func(fn func(SeedLinkDataPacket)) { publish = fn }}
	p := streamingProvider{run: func(ctx context.Context, _ func([]SeedLinkDataPacket) error) error {
		publish(secondPacket(epoch, 1))
		return ctx.Err()
	}}
	if err := (&END{mseedio.INT32}).Callback(c, p, sub); !errors.Is(err, ErrPendingOverflow) || c.Streaming {
		t.Fatalf("overflow: %v", err)
	}
}

func TestHistoryWriteTimeout(t *testing.T) {
	server, peer := net.Pipe()
	defer server.Close()
	defer peer.Close()
	c := historyClient(server)
	c.StreamOptions.WriteTimeout = 10 * time.Millisecond
	var timeout net.Error
	if err := (&END{mseedio.INT32}).Callback(c, testProvider{}, &testConsumer{}); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("want timeout, got %v", err)
	}
}

type discardConn struct {
	memoryConn
	writes int
}

func (c *discardConn) Write(b []byte) (int, error) { c.writes++; return len(b), nil }
func BenchmarkHistory(b *testing.B) {
	const n = 1024
	raw := make([]SeedLinkDataPacket, n)
	records := make([]SeedLinkRecord, n)
	for i := range raw {
		raw[i] = secondPacket(epoch, i)
		raw[i].SampleRate = 100
		raw[i].DataArr = make([]int32, 100)
		at := epoch.Add(time.Duration(i) * time.Second)
		_, buf, err := SendSeedLinkPacket("STA", "00", "NW", mseedio.STEIM1, int64(i), raw[i])
		if err != nil {
			b.Fatal(err)
		}
		records[i] = SeedLinkRecord{StartTime: at, EndTime: at.Add(time.Second), Channel: "BHZ"}
		copy(records[i].Record[:], buf[8:])
	}
	for name, p := range map[string]SeedLinkProvider{"QueryHistory": testProvider{raw}, "StreamHistory": streamingProvider{run: func(ctx context.Context, yield func([]SeedLinkDataPacket) error) error { return yield(raw) }}, "StreamRecords": recordProvider{records: records}} {
		b.Run(name, func(b *testing.B) {
			conn := &discardConn{}
			b.ReportAllocs()
			b.SetBytes(n * 520)
			for i := 0; i < b.N; i++ {
				if err := (&END{mseedio.STEIM1}).Callback(historyClient(conn), p, &testConsumer{}); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(conn.writes)/float64(b.N), "writes/op")
		})
	}
}

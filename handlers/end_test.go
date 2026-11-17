package handlers

import (
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"github.com/bclswl0827/mseedio"
)

func TestEndBridgesNegotiationDelay(t *testing.T) {
	started := time.Date(2024, 1, 2, 3, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		callback func(*SeedLinkClient, SeedLinkProvider, SeedLinkConsumer, ...string) error
		args     []string
		first    int
	}{
		{name: "TIME", callback: (&TIME{}).Callback, args: []string{"2024,01,02,03,00,00"}},
		{name: "DATA", callback: (&DATA{}).Callback, first: 2},
		{name: "DATA sequence", callback: (&DATA{}).Callback, args: []string{"000001"}, first: 2},
		{name: "DATA timestamp", callback: (&DATA{}).Callback, args: []string{"000001", "2024,01,02,03,00,00"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn := &memoryConn{}
			client := &SeedLinkClient{Conn: conn, Station: "STA", Network: "NW", Location: "00"}
			provider := &handoffProvider{now: started.Add(2 * time.Second)}
			var publish func(SeedLinkDataPacket)
			consumer := &testConsumer{onSubscribe: func(handler func(SeedLinkDataPacket)) {
				publish = handler
				// Subscription completes after the delayed END arrives.
				provider.now = started.Add(5 * time.Second)
				handler(secondPacket(started, 5))
			}}
			provider.query = func(from, to time.Time, _ []SeedLinkChannel) ([]SeedLinkDataPacket, error) {
				if !from.Equal(started.Add(time.Duration(tt.first) * time.Second)) {
					t.Errorf("history start = %s", from)
				}
				if !to.Equal(started.Add(5 * time.Second)) {
					t.Errorf("history end = %s, want subscription time", to)
				}
				var history []SeedLinkDataPacket
				for ts := from; ts.Before(to); ts = ts.Add(time.Second) {
					history = append(history, secondPacket(started, int(ts.Sub(started)/time.Second)))
				}
				// A live record arrives while the history query is still running.
				publish(secondPacket(started, 6))
				return history, nil
			}
			if err := tt.callback(client, provider, consumer, tt.args...); err != nil {
				t.Fatal(err)
			}
			replyLength := len(conn.Bytes())
			if err := (&END{DataType: mseedio.INT32}).Callback(client, provider, consumer); err != nil {
				t.Fatal(err)
			}
			publish(secondPacket(started, 7))
			assertSecondRecords(t, conn.Bytes()[replyLength:], started, tt.first, 8)
		})
	}
}

func TestEndPreservesExplicitHistoryEnd(t *testing.T) {
	started := time.Date(2024, 1, 2, 3, 0, 0, 0, time.UTC)
	client := &SeedLinkClient{Conn: &memoryConn{}}
	provider := &handoffProvider{now: started.Add(2 * time.Second)}
	provider.query = func(_, to time.Time, _ []SeedLinkChannel) ([]SeedLinkDataPacket, error) {
		if !to.Equal(started.Add(time.Second)) {
			t.Errorf("history end = %s, want explicit end", to)
		}
		return nil, nil
	}
	consumer := &testConsumer{}
	if err := (&TIME{}).Callback(client, provider, consumer, "2024,01,02,03,00,00", "2024,01,02,03,00,01"); err != nil {
		t.Fatal(err)
	}
	provider.now = started.Add(5 * time.Second)
	if err := (&END{DataType: mseedio.INT32}).Callback(client, provider, consumer); err != nil {
		t.Fatal(err)
	}
}

func TestEndBuffersLiveDataDuringSlowHistoryWrite(t *testing.T) {
	started := time.Date(2024, 1, 2, 3, 0, 0, 0, time.UTC)
	conn := &blockedHistoryConn{
		memoryConn: &memoryConn{},
		started:    make(chan struct{}),
		release:    make(chan struct{}),
	}
	defer func() {
		select {
		case <-conn.release:
		default:
			close(conn.release)
		}
	}()
	client := &SeedLinkClient{
		Conn: conn, Station: "STA", Network: "NW", Location: "00",
		StartTime: started,
	}
	var publish func(SeedLinkDataPacket)
	consumer := &testConsumer{onSubscribe: func(handler func(SeedLinkDataPacket)) {
		publish = handler
		handler(secondPacket(started, 1))
	}}
	provider := testProvider{history: []SeedLinkDataPacket{secondPacket(started, 0), secondPacket(started, 2)}}
	done := make(chan error, 1)
	go func() { done <- (&END{DataType: mseedio.INT32}).Callback(client, provider, consumer) }()
	select {
	case <-conn.started:
	case <-time.After(time.Second):
		t.Fatal("history write did not start")
	}
	published := make(chan struct{})
	go func() {
		publish(secondPacket(started, 3))
		close(published)
	}()
	select {
	case <-published:
	case <-time.After(time.Second):
		t.Error("live callback blocked on history network write")
	}
	close(conn.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("END did not finish")
	}
	select {
	case <-published:
	case <-time.After(time.Second):
		t.Fatal("live callback did not finish")
	}
	assertSecondRecords(t, conn.Bytes(), started, 0, 4)
}

func TestEndCompletesPastTimeWindow(t *testing.T) {
	started := time.Date(2024, 1, 2, 3, 0, 0, 0, time.UTC)
	for _, empty := range []bool{false, true} {
		name := "data"
		if empty {
			name = "empty"
		}
		t.Run(name, func(t *testing.T) {
			conn := &completedWindowConn{memoryConn: &memoryConn{}}
			client := &SeedLinkClient{
				Conn: conn, Station: "STA", Network: "NW", Location: "00",
				StartTime: started.Add(500 * time.Millisecond),
				EndTime:   started.Add(2500 * time.Millisecond),
			}
			provider := &handoffProvider{now: started.Add(5 * time.Second)}
			provider.query = func(from, to time.Time, _ []SeedLinkChannel) ([]SeedLinkDataPacket, error) {
				if !from.Equal(client.StartTime) || !to.Equal(client.EndTime) {
					t.Errorf("history bounds = %s to %s", from, to)
				}
				if empty {
					return nil, nil
				}
				return []SeedLinkDataPacket{
					{Timestamp: started.UnixMilli(), SampleRate: 2, Channel: "BHZ", DataArr: []int32{1, 2, 3, 4}},
					{Timestamp: started.Add(2 * time.Second).UnixMilli(), SampleRate: 2, Channel: "BHZ", DataArr: []int32{5, 6, 7, 8}},
					secondPacket(started, 3),
				}, nil
			}
			consumer := &testConsumer{onSubscribe: func(func(SeedLinkDataPacket)) {
				t.Error("completed history window subscribed to live data")
			}}
			if err := (&END{DataType: mseedio.INT32}).Callback(client, provider, consumer); err != nil {
				t.Fatal(err)
			}
			if !conn.closed || client.Streaming {
				t.Error("completed history window left the connection streaming")
			}
			output := conn.Bytes()
			if empty {
				if string(output) != "END" {
					t.Fatalf("empty window reply = %q, want END", output)
				}
				return
			}
			if len(output) != 1043 || string(output[1040:]) != "END" {
				t.Fatalf("window reply length = %d, want two records followed by END", len(output))
			}
			for index, count := range []int32{3, 1} {
				offset := index * 520
				var header mseedio.FixedSection
				if err := header.Parse(output[offset+8:offset+56], mseedio.MSBFIRST); err != nil {
					t.Fatal(err)
				}
				wantTime := client.StartTime
				if index == 1 {
					wantTime = started.Add(2 * time.Second)
				}
				if header.SamplesNumber != count || !header.StartTime.Equal(wantTime) {
					t.Errorf("record %d: %d samples at %s, want %d at %s", index, header.SamplesNumber, header.StartTime, count, wantTime)
				}
			}
		})
	}
}

func secondPacket(started time.Time, second int) SeedLinkDataPacket {
	return SeedLinkDataPacket{
		Timestamp:  started.Add(time.Duration(second) * time.Second).UnixMilli(),
		SampleRate: 1, Channel: "BHZ", DataArr: []int32{int32(second + 1)},
	}
}

func assertSecondRecords(t *testing.T, data []byte, started time.Time, first, end int) {
	t.Helper()
	if len(data) != (end-first)*520 {
		t.Fatalf("stream length = %d, want %d", len(data), (end-first)*520)
	}
	for second := first; second < end; second++ {
		offset := (second - first) * 520
		var header mseedio.FixedSection
		if err := header.Parse(data[offset+8:offset+56], mseedio.MSBFIRST); err != nil {
			t.Fatal(err)
		}
		wantTime := started.Add(time.Duration(second) * time.Second)
		if header.SamplesNumber != 1 || !header.StartTime.Equal(wantTime) {
			t.Errorf("record %d: %d samples at %s, want one at %s", second, header.SamplesNumber, header.StartTime, wantTime)
		}
		if sample := int32(binary.BigEndian.Uint32(data[offset+72 : offset+76])); sample != int32(second+1) {
			t.Errorf("record %d: sample = %d, want %d", second, sample, second+1)
		}
	}
}

type handoffProvider struct {
	testProvider
	now   time.Time
	query func(time.Time, time.Time, []SeedLinkChannel) ([]SeedLinkDataPacket, error)
}

func (p *handoffProvider) GetCurrentTime() time.Time { return p.now }
func (p *handoffProvider) QueryHistory(from, to time.Time, channels []SeedLinkChannel) ([]SeedLinkDataPacket, error) {
	return p.query(from, to, channels)
}

type blockedHistoryConn struct {
	*memoryConn
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

type completedWindowConn struct {
	*memoryConn
	closed bool
}

func (c *completedWindowConn) Close() error {
	c.closed = true
	return nil
}

func (c *blockedHistoryConn) Write(data []byte) (int, error) {
	c.once.Do(func() {
		close(c.started)
		<-c.release
	})
	return c.memoryConn.Write(data)
}

// countSamples returns the samples carried by a stream of 520-byte records.
func countSamples(t *testing.T, output []byte) int {
	t.Helper()
	var total int
	for offset := 0; offset+520 <= len(output); offset += 520 {
		var fixed mseedio.FixedSection
		if err := fixed.Parse(output[offset+8:offset+56], mseedio.MSBFIRST); err != nil {
			t.Fatal(err)
		}
		total += int(fixed.SamplesNumber)
	}
	return total
}

func TestEndKeepsSamplesFromFastSamplingClock(t *testing.T) {
	for _, rate := range []int{50, 250} {
		for _, ppm := range []int{10, 50, 100, -50} {
			started := time.Date(2024, 1, 2, 3, 0, 0, 0, time.UTC)
			conn := &memoryConn{}
			client := &SeedLinkClient{Conn: conn, Station: "STA", Network: "NW", Location: "00", StartTime: started}
			// One-second records from a clock running ppm fast: each record's
			// measured start comes slightly before the previous nominal end.
			const records = 1800
			history := make([]SeedLinkDataPacket, records)
			for i := range history {
				at := started.Add(900*time.Microsecond + time.Duration(i)*(time.Second-time.Duration(ppm)*time.Microsecond))
				history[i] = SeedLinkDataPacket{Timestamp: at.UnixMilli(), SampleRate: rate, Channel: "BHZ", DataArr: make([]int32, rate)}
			}
			if err := (&END{DataType: mseedio.INT32}).Callback(client, testProvider{history: history}, &testConsumer{}); err != nil {
				t.Fatal(err)
			}
			if got := countSamples(t, conn.Bytes()); got != records*rate {
				t.Fatalf("%d Hz at %+d ppm sent %d samples, want %d", rate, ppm, got, records*rate)
			}
		}
	}
}

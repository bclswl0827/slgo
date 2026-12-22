package handlers

import (
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"net"
	"sync"
	"time"
)

// The Seedlink protocol specifies that the maximum length of a data packet is 512 bytes.
// which can accommodate approximately 100 samples (int32, 4 bytes each).
// Samples more than 100 will be split into chunks of 100 samples per packet.
const CHUNK_SIZE = 100

// SeedLink handshake constant flags
const RELEASE = "SeedLink v3.1 AnyShake Edition (Basic implementation in Go, repository: https://github.com/bclswl0827/slgo) :: SLPROTO:3.1 CAP EXTREPLY NSWILDCARD BATCH WS:13"

// SeedLink error flags
const (
	FLAG_INF = iota
	FLAG_ERR
)

// SeedLink response data
const (
	RES_OK  = "OK\r\n"
	RES_ERR = "ERROR\r\n"
	RES_END = "END"
)

// SeedLinkChannel is a negotiated selector. After END resolves it against
// GetStreams, it names one concrete advertised stream.
type SeedLinkChannel struct {
	ChannelName string
	ChannelType string
	// Location is empty when the selector did not constrain the location.
	Location string
}

// StreamOptions controls per-connection limits. Zero uses the default;
// a negative value disables that limit.
type StreamOptions struct {
	WriteTimeout    time.Duration // per write, default 30 seconds
	MaxPendingBytes int           // queued live samples and packet headers, default 16 MiB
}

type SeedLinkClient struct {
	net.Conn
	Context       context.Context
	StreamOptions StreamOptions

	sequenceMutex sync.Mutex
	sequence      int64
	writeMutex    sync.Mutex
	stateMutex    sync.RWMutex
	batch         bool
	onData        func(*SeedLinkClient, []byte)

	Streaming bool
	Network   string
	Station   string
	Location  string
	Channels  []SeedLinkChannel
	StartTime time.Time
	EndTime   time.Time

	// implicitStart marks a StartTime set by DATA without a time argument. That
	// history only bridges negotiation latency, so its failure is not fatal.
	implicitStart bool
}

// Write serializes writes to a client connection. Streaming callbacks and
// command handlers may write concurrently, but SeedLink records must never be
// interleaved on the wire.
func (c *SeedLinkClient) Write(data []byte) (int, error) {
	return c.write(data, false)
}

func (c *SeedLinkClient) write(data []byte, reusable bool) (int, error) {
	if c == nil || c.Conn == nil {
		return 0, net.ErrClosed
	}

	c.stateMutex.RLock()
	suppress := c.batch && (bytes.Equal(data, []byte(RES_OK)) || bytes.Equal(data, []byte(RES_ERR)))
	hook := c.onData
	c.stateMutex.RUnlock()
	if suppress {
		return len(data), nil
	}

	c.writeMutex.Lock()
	timeout := c.StreamOptions.WriteTimeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	if timeout > 0 {
		if err := c.Conn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
			c.writeMutex.Unlock()
			return 0, err
		}
	}
	written := 0
	var err error
	for written < len(data) {
		var n int
		n, err = c.Conn.Write(data[written:])
		written += n
		if err != nil {
			break
		}
		if n == 0 {
			err = io.ErrNoProgress
			break
		}
	}
	c.writeMutex.Unlock()

	if hook != nil && written > 0 {
		data = data[:written]
		// A hook may retain the bytes across future buffer reuse.
		if reusable {
			data = bytes.Clone(data)
		}
		hook(c, data)
	}
	return written, err
}

// SetDataHandler configures the callback invoked after bytes are written to
// the connection. It is primarily used by SeedLinkServer to implement OnData.
func (c *SeedLinkClient) SetDataHandler(handler func(*SeedLinkClient, []byte)) {
	c.stateMutex.Lock()
	c.onData = handler
	c.stateMutex.Unlock()
}

func (c *SeedLinkClient) enableBatchMode() {
	c.stateMutex.Lock()
	c.batch = true
	c.stateMutex.Unlock()
}

// SeedLink event hooks interface
type SeedLinkHooks interface {
	OnConnection(client *SeedLinkClient)
	OnData(client *SeedLinkClient, data []byte)
	OnClose(client *SeedLinkClient)
	OnCommand(client *SeedLinkClient, command []string)
}

// Station field model of INFO STATIONS command
type SeedLinkStation struct {
	XMLName       xml.Name `xml:"station"`
	BeginSequence string   `xml:"begin_seq,attr"`
	EndSequence   string   `xml:"end_seq,attr"`
	Station       string   `xml:"name,attr"`
	Network       string   `xml:"network,attr"`
	Description   string   `xml:"description,attr"`
}

// Stream field model of INFO STREAMS command
type SeedLinkStream struct {
	XMLName   xml.Name `xml:"stream"`
	BeginTime string   `xml:"begin_time,attr"`
	EndTime   string   `xml:"end_time,attr"`
	SeedName  string   `xml:"seedname,attr"`
	Location  string   `xml:"location,attr"`
	Type      string   `xml:"type,attr"`
	// Exclusive attribute to match station
	Station string `xml:"station,attr"`
}

// Capability field model of INFO CAPABILITY command
type SeedLinkCapability struct {
	XMLName xml.Name `xml:"capability"`
	Name    string   `xml:"name,attr"`
}

// SeedLink data packet model
type SeedLinkDataPacket struct {
	Timestamp  int64 // Unix milliseconds of the first sample.
	SampleRate int
	Channel    string
	DataArr    []int32
}

// Provider interface for SeedLink server to get information
type SeedLinkProvider interface {
	GetSoftware() string
	GetStartTime() time.Time
	GetCurrentTime() time.Time
	GetOrganization() string
	GetStations() []SeedLinkStation
	GetStreams() []SeedLinkStream
	GetCapabilities() []SeedLinkCapability
	QueryHistory(startTime, endTime time.Time, channels []SeedLinkChannel) ([]SeedLinkDataPacket, error)
}

// SeedLinkHistoryStreamer optionally replaces QueryHistory. Yield non-empty
// batches in global timestamp order, synchronously, stopping on error or ctx.Done.
// The provider may reuse samples after yield returns.
type SeedLinkHistoryStreamer interface {
	StreamHistory(ctx context.Context, start, end time.Time, channels []SeedLinkChannel, yield func([]SeedLinkDataPacket) error) error
}

// SeedLinkRecord describes one 512-byte MiniSEED 2 record. EndTime is exclusive.
// Metadata must match the record. See README for supported encodings.
type SeedLinkRecord struct {
	StartTime, EndTime time.Time
	Channel            string
	Record             [512]byte
}

// SeedLinkRecordProvider takes precedence over SeedLinkHistoryStreamer. Yield
// records synchronously in start-time order and propagate any yield error.
type SeedLinkRecordProvider interface {
	StreamRecords(ctx context.Context, start, end time.Time, channels []SeedLinkChannel, yield func(SeedLinkRecord) error) error
}

// Consumer interface for SeedLink server to stream data
type SeedLinkConsumer interface {
	Subscribe(clientId string, channels []SeedLinkChannel, eventHandler func(SeedLinkDataPacket)) error
	Unsubscribe(clientId string) error
}

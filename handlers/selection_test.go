package handlers

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bclswl0827/mseedio"
)

type multiStreamProvider struct {
	handoffProvider
	streams []SeedLinkStream
}

func (p *multiStreamProvider) GetStations() []SeedLinkStation {
	return []SeedLinkStation{{Station: "SHAKE", Network: "AS"}}
}
func (p *multiStreamProvider) GetStreams() []SeedLinkStream { return p.streams }

func newMultiStreamProvider() *multiStreamProvider {
	return &multiStreamProvider{
		handoffProvider: handoffProvider{now: time.Date(2024, 1, 2, 3, 0, 0, 0, time.UTC)},
		streams: []SeedLinkStream{
			{Station: "SHAKE", Location: "00", SeedName: "EHZ", Type: "D"},
			{Station: "SHAKE", Location: "00", SeedName: "EHE", Type: "D"},
			{Station: "SHAKE", Location: "00", SeedName: "EHN", Type: "D"},
			{Station: "SHAKE", Location: "10", SeedName: "HNZ", Type: "D"},
		},
	}
}

func channelNames(channels []SeedLinkChannel) string {
	names := make([]string, len(channels))
	for i, c := range channels {
		names[i] = c.Location + c.ChannelName
	}
	return strings.Join(names, ",")
}

func TestStationRejectsUnadvertisedIdentity(t *testing.T) {
	provider := newMultiStreamProvider()
	for _, args := range [][]string{{"FAKE", "XX"}, {"SHAKE", "XX"}, {"FAKE", "AS"}} {
		conn := &memoryConn{}
		client := &SeedLinkClient{Conn: conn}
		_ = (&STATION{}).Callback(client, provider, nil, args...)
		if conn.String() != RES_ERR || client.Station != "" {
			t.Errorf("STATION %v = %q, station %q; want rejection", args, conn.String(), client.Station)
		}
	}
	for _, args := range [][]string{{"shake", "as"}, {"SHAKE"}, {"SH*", "A?"}} {
		conn := &memoryConn{}
		client := &SeedLinkClient{Conn: conn}
		_ = (&STATION{}).Callback(client, provider, nil, args...)
		if conn.String() != RES_OK || client.Station != "SHAKE" || client.Network != "AS" {
			t.Errorf("STATION %v = %q, %s.%s; want canonical AS.SHAKE", args, conn.String(), client.Network, client.Station)
		}
	}
}

func TestResolveSelectionExpandsSelectors(t *testing.T) {
	tests := []struct {
		selectors []string
		want      string
	}{
		{nil, "00EHZ,00EHE,00EHN,10HNZ"},
		{[]string{"???"}, "00EHZ,00EHE,00EHN,10HNZ"},
		{[]string{"EH?"}, "00EHZ,00EHE,00EHN"},
		{[]string{"??Z"}, "00EHZ,10HNZ"},
		{[]string{"10???"}, "10HNZ"},
		{[]string{"EHZ.D"}, "00EHZ"},
		{[]string{"???", "!EHE"}, "00EHZ,00EHN,10HNZ"},
		{[]string{"!??Z"}, "00EHE,00EHN"},
	}
	for _, tt := range tests {
		provider := newMultiStreamProvider()
		client := &SeedLinkClient{Conn: &memoryConn{}}
		for _, s := range tt.selectors {
			if err := (&SELECT{}).Callback(client, provider, nil, s); err != nil {
				t.Fatal(err)
			}
		}
		if err := resolveSelection(client, provider); err != nil {
			t.Fatalf("%v: %v", tt.selectors, err)
		}
		if got := channelNames(client.Channels); got != tt.want {
			t.Errorf("%v resolved to %s, want %s", tt.selectors, got, tt.want)
		}
		if client.Station != "SHAKE" || client.Network != "AS" {
			t.Errorf("%v: uni-station identity = %s.%s", tt.selectors, client.Network, client.Station)
		}
	}

	client := &SeedLinkClient{Conn: &memoryConn{}, Channels: []SeedLinkChannel{{ChannelName: "BHZ"}}}
	if err := resolveSelection(client, newMultiStreamProvider()); !errors.Is(err, errNoStreams) {
		t.Fatalf("unmatched selector error = %v", err)
	}
}

func TestEndLabelsRecordsWithAdvertisedIdentity(t *testing.T) {
	started := time.Date(2024, 1, 2, 3, 0, 0, 0, time.UTC)
	provider := newMultiStreamProvider()
	conn := &memoryConn{}
	client := &SeedLinkClient{Conn: conn}
	// No STATION command and a selector with a bogus location for a 3-char name.
	_ = (&SELECT{}).Callback(client, provider, nil, "HNZ")
	var subscribed []SeedLinkChannel
	consumer := &testConsumer{onSubscribe: func(handler func(SeedLinkDataPacket)) {
		handler(SeedLinkDataPacket{Timestamp: started.UnixMilli(), SampleRate: 1, Channel: "HNZ", DataArr: []int32{1}})
	}}
	conn.Reset()
	if err := (&END{DataType: mseedio.INT32}).Callback(client, provider, &recordingConsumer{testConsumer: consumer, channels: &subscribed}); err != nil {
		t.Fatal(err)
	}
	if channelNames(subscribed) != "10HNZ" {
		t.Fatalf("subscribed channels = %s", channelNames(subscribed))
	}
	var header mseedio.FixedSection
	if err := header.Parse(conn.Bytes()[8:56], mseedio.MSBFIRST); err != nil {
		t.Fatal(err)
	}
	got := strings.Join([]string{header.NetworkCode, header.StationCode, header.LocationCode, header.ChannelCode}, ".")
	if got != "AS.SHAKE.10.HNZ" {
		t.Fatalf("record identity = %q, want AS.SHAKE.10.HNZ", got)
	}
}

func TestImplicitDataStartToleratesHistoryFailure(t *testing.T) {
	started := time.Date(2024, 1, 2, 3, 0, 0, 0, time.UTC)
	provider := &handoffProvider{now: started}
	provider.query = func(time.Time, time.Time, []SeedLinkChannel) ([]SeedLinkDataPacket, error) {
		return nil, errors.New("database unavailable")
	}
	var publish func(SeedLinkDataPacket)
	consumer := &testConsumer{onSubscribe: func(handler func(SeedLinkDataPacket)) { publish = handler }}

	conn := &memoryConn{}
	client := &SeedLinkClient{Conn: conn, Station: "STA", Network: "NW", Location: "00"}
	if err := (&DATA{}).Callback(client, provider, consumer); err != nil {
		t.Fatal(err)
	}
	conn.Reset()
	if err := (&END{DataType: mseedio.INT32}).Callback(client, provider, consumer); err != nil {
		t.Fatalf("live-only DATA failed on history error: %v", err)
	}
	publish(secondPacket(started, 0))
	assertSecondRecords(t, conn.Bytes(), started, 0, 1)

	// An explicit history request must still report the failure.
	client = &SeedLinkClient{Conn: &memoryConn{}, Station: "STA", Network: "NW", Location: "00"}
	if err := (&TIME{}).Callback(client, provider, consumer, "2024,01,02,02,00,00"); err != nil {
		t.Fatal(err)
	}
	if err := (&END{DataType: mseedio.INT32}).Callback(client, provider, consumer); err == nil {
		t.Fatal("explicit TIME request ignored history failure")
	}
}

func TestMatchCode(t *testing.T) {
	for _, tt := range []struct {
		pattern, value string
		want           bool
	}{
		{"EHZ", "ehz", true}, {"E?Z", "EHZ", true}, {"*", "", true}, {"*Z", "EHZ", true},
		{"E*", "EHZ", true}, {"E*N", "EHZ", false}, {"??", "EHZ", false}, {"EHZ", "EH", false},
	} {
		if got := matchCode(tt.pattern, tt.value); got != tt.want {
			t.Errorf("matchCode(%q, %q) = %v", tt.pattern, tt.value, got)
		}
	}
	if !matchLocation("--", "  ") || !matchLocation("--", "") || matchLocation("--", "00") || !matchLocation("", "10") {
		t.Error("matchLocation mishandles blank locations")
	}
}

type recordingConsumer struct {
	*testConsumer
	channels *[]SeedLinkChannel
}

func (c *recordingConsumer) Subscribe(id string, channels []SeedLinkChannel, handler func(SeedLinkDataPacket)) error {
	*c.channels = append([]SeedLinkChannel(nil), channels...)
	return c.testConsumer.Subscribe(id, channels, handler)
}

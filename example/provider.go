package main

import (
	"context"
	"errors"
	"time"

	"github.com/bclswl0827/slgo/handlers"
	"github.com/samber/lo"
)

type provider struct {
	startTime time.Time
}

func (p *provider) GetSoftware() string {
	return "slgo"
}

func (p *provider) GetStartTime() time.Time {
	return p.startTime
}

func (p *provider) GetCurrentTime() time.Time {
	return time.Now().UTC()
}

func (p *provider) GetOrganization() string {
	return "anyshake.org"
}

func (p *provider) GetStations() []handlers.SeedLinkStation {
	return []handlers.SeedLinkStation{
		{
			BeginSequence: "000000",
			EndSequence:   "FFFFFF",
			Station:       "SHAKE",
			Network:       "AS",
			Description:   "Sample station",
		},
	}
}

func (p *provider) GetStreams() []handlers.SeedLinkStream {
	return []handlers.SeedLinkStream{
		{
			BeginTime: p.GetStartTime().UTC().Format("2006-01-02 15:04:05"),
			EndTime:   p.GetCurrentTime().UTC().Format("2006-01-02 15:04:05"),
			SeedName:  "EHZ",
			Location:  "00",
			Type:      "D",
			Station:   "SHAKE", // Should match the station name in GetStations
		},
		{
			BeginTime: p.GetStartTime().UTC().Format("2006-01-02 15:04:05"),
			EndTime:   p.GetCurrentTime().UTC().Format("2006-01-02 15:04:05"),
			SeedName:  "EHE",
			Location:  "00",
			Type:      "D",
			Station:   "SHAKE", // Should match the station name in GetStations
		},
		{
			BeginTime: p.GetStartTime().UTC().Format("2006-01-02 15:04:05"),
			EndTime:   p.GetCurrentTime().UTC().Format("2006-01-02 15:04:05"),
			SeedName:  "EHN",
			Location:  "00",
			Type:      "D",
			Station:   "SHAKE", // Should match the station name in GetStations
		},
	}
}

func (p *provider) GetCapabilities() []handlers.SeedLinkCapability {
	return []handlers.SeedLinkCapability{
		{Name: "info:all"}, {Name: "info:gaps"}, {Name: "info:streams"},
		{Name: "dialup"}, {Name: "info:id"}, {Name: "multistation"},
		{Name: "window-extraction"}, {Name: "info:connections"},
		{Name: "info:capabilities"}, {Name: "info:stations"},
	}
}

func (p *provider) QueryHistory(startTime, endTime time.Time, channels []handlers.SeedLinkChannel) ([]handlers.SeedLinkDataPacket, error) {
	var history []handlers.SeedLinkDataPacket
	err := p.StreamHistory(context.Background(), startTime, endTime, channels, func(batch []handlers.SeedLinkDataPacket) error {
		history = append(history, batch...)
		return nil
	})
	return history, err
}

// StreamHistory generates one bounded batch at a time, in timestamp order.
func (p *provider) StreamHistory(ctx context.Context, startTime, endTime time.Time, channels []handlers.SeedLinkChannel, yield func([]handlers.SeedLinkDataPacket) error) error {
	channels = lo.Filter(channels, func(item handlers.SeedLinkChannel, _ int) bool {
		return lo.Contains([]string{"EHN", "EHE", "EHZ"}, item.ChannelName)
	})
	if len(channels) == 0 {
		return errors.New("no available channel!")
	}

	dataPackets := make([]handlers.SeedLinkDataPacket, 0, 126)

	// Generate full seconds; the server trims samples before the requested time.
	firstRecord := startTime.Truncate(time.Second)
	for recordTime := firstRecord; recordTime.Before(endTime); recordTime = recordTime.Add(time.Second) {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, channel := range channels {
			dataPacket := handlers.SeedLinkDataPacket{
				Timestamp:  recordTime.UnixMilli(),
				SampleRate: SAMPLE_RATE,
				Channel:    channel.ChannelName,
				DataArr:    generateSineWave(SAMPLE_RATE),
			}
			dataPackets = append(dataPackets, dataPacket)
			if len(dataPackets) == cap(dataPackets) {
				if err := yield(dataPackets); err != nil {
					return err
				}
				dataPackets = dataPackets[:0]
			}
		}
	}

	if len(dataPackets) != 0 {
		return yield(dataPackets)
	}
	return nil
}

package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/bclswl0827/slgo"
	cmap "github.com/orcaman/concurrent-map/v2"
	messagebus "github.com/vardius/message-bus"
)

const (
	HOST = "0.0.0.0"
	PORT = 18000
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	messageBus := messagebus.New(65535)

	// Create a new ticker that will publish a message every second
	ticker := time.NewTicker(time.Second)
	go func() {
		for {
			tick := <-ticker.C
			messageBus.Publish(TOPIC_NAME, &adcRawData{
				SampleRate: SAMPLE_RATE,
				Timestamp:  tick.Truncate(time.Second).UnixMilli(),
				Channel_1:  generateSineWave(SAMPLE_RATE),
				Channel_2:  generateSineWave(SAMPLE_RATE),
				Channel_3:  generateSineWave(SAMPLE_RATE),
			})
		}
	}()

	log.Println("test this server with Swarm client: https://volcanoes.usgs.gov/software/swarm/download.shtml")
	log.Printf("starting SeedLink server on %s:%d", HOST, PORT)

	// Create a new SeedLink server with the provider, consumer, and hooks implementations
	server := slgo.New(
		&provider{
			startTime: time.Now().UTC(),
		},
		&consumer{
			messageBus:  messageBus,
			subscribers: cmap.New[eventHandler](),
		},
		&hooks{},
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	err := server.Start(ctx, HOST, PORT, slgo.CompressionSteim1)
	if err != nil {
		log.Fatalln(err)
	}

	log.Println("Stop SeedLink server")
	ticker.Stop()
	stop()
}

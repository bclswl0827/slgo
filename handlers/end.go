package handlers

import (
	"sort"
	"sync"
	"time"
)

type END struct {
	DataType int
}

// Callback of "END" command, implements handler interface
func (e *END) Callback(client *SeedLinkClient, provider SeedLinkProvider, consumer SeedLinkConsumer, args ...string) error {
	var (
		station  = client.Station
		location = client.Location
		network  = client.Network
	)
	clientID := client.RemoteAddr().String()
	// A completed TIME window is a finite extraction, not a request to keep
	// streaming from the time END arrives.
	historyOnly := !client.EndTime.IsZero() && !client.EndTime.After(provider.GetCurrentTime())

	var (
		deliveryMutex sync.Mutex
		pending       []SeedLinkDataPacket
		historyReady  bool
		failed        bool
		sentThrough   = make(map[string]time.Time)
	)
	deliver := func(data SeedLinkDataPacket) error {
		startTime := time.UnixMilli(data.Timestamp).UTC()
		if data.SampleRate > 0 && len(data.DataArr) > 0 {
			previousEnd, sent := sentThrough[data.Channel]
			if previousEnd.Before(client.StartTime) {
				previousEnd, sent = client.StartTime, false
			}
			if previousEnd.After(startTime) {
				overlap := previousEnd.Sub(startTime)
				// Millisecond timestamps can round a contiguous record back by less
				// than one millisecond. Preserve its samples and correct the time.
				if overlap < time.Millisecond && data.SampleRate < 1000 {
					startTime = previousEnd
				} else if !sent || overlap >= halfSamplePeriod(data.SampleRate) {
					// Less than half a sample after an already sent record is not a
					// real overlap: a sampling clock slightly faster than nominal
					// makes the previous nominal end run past this record's start.
					// Those samples are new and keep their own time, as MiniSEED
					// treats such records as continuous. Shifting them to the
					// previous end would accumulate the drift and drop samples.
					//
					// Find the first sample at or after the end of this channel's
					// previous record. Search avoids overflowing rate * duration.
					skip := sort.Search(len(data.DataArr), func(i int) bool {
						return !sampleTime(startTime, i, data.SampleRate).Before(previousEnd)
					})
					if skip >= len(data.DataArr) {
						return nil
					}
					startTime = sampleTime(startTime, skip, data.SampleRate)
					data.DataArr = data.DataArr[skip:]
				}
			}
			if historyOnly {
				keep := sort.Search(len(data.DataArr), func(i int) bool {
					return !sampleTime(startTime, i, data.SampleRate).Before(client.EndTime)
				})
				if keep == 0 {
					return nil
				}
				data.DataArr = data.DataArr[:keep]
			}
		}
		newSeq, dataBytes, recordEnd, err := sendSeedLinkPacketAt(
			station, location, network, e.DataType, client.GetSequence(), data, startTime,
		)
		if err != nil {
			return err
		}
		if len(dataBytes) > 0 {
			if _, err = client.Write(dataBytes); err != nil {
				return err
			}
		}
		client.SetSequence(newSeq)
		sentThrough[data.Channel] = recordEnd
		return nil
	}

	var err error
	if !historyOnly {
		// Subscribe before querying history so live packets arriving during the
		// query can be queued and delivered after the historical window.
		err = consumer.Subscribe(
			clientID,
			client.Channels,
			func(data SeedLinkDataPacket) {
				deliveryMutex.Lock()
				defer deliveryMutex.Unlock()
				if failed {
					return
				}
				if !historyReady {
					data.DataArr = append([]int32(nil), data.DataArr...)
					pending = append(pending, data)
					return
				}
				if err := deliver(data); err != nil {
					failed = true
					_ = client.Close()
				}
			},
		)
		if err != nil {
			_, _ = client.Write([]byte(RES_ERR))
			return err
		}
		client.Streaming = true
	}

	var records []SeedLinkDataPacket
	if !client.StartTime.IsZero() {
		endTime := client.EndTime
		if endTime.IsZero() {
			// Take the cutoff after subscribing. Packets published while history
			// is queried or sent are buffered by the subscription above.
			endTime = provider.GetCurrentTime()
		}
		records, err = provider.QueryHistory(client.StartTime, endTime, client.Channels)
		if err != nil {
			deliveryMutex.Lock()
			failed = true
			deliveryMutex.Unlock()
			if client.Streaming {
				_ = consumer.Unsubscribe(clientID)
				client.Streaming = false
			}
			_, _ = client.Write([]byte(RES_ERR))
			return err
		}
		records = append([]SeedLinkDataPacket(nil), records...)
	}

	deliveryMutex.Lock()
	records = append(records, pending...)
	pending = nil
	deliveryMutex.Unlock()

	for {
		sort.SliceStable(records, func(i, j int) bool {
			return records[i].Timestamp < records[j].Timestamp
		})
		// historyReady stays false while this goroutine writes, allowing live
		// callbacks to enqueue without waiting for slow network writes.
		for _, dataPacket := range records {
			if err = deliver(dataPacket); err != nil {
				break
			}
		}

		deliveryMutex.Lock()
		if err != nil {
			failed = true
			deliveryMutex.Unlock()
			if client.Streaming {
				_ = consumer.Unsubscribe(clientID)
				client.Streaming = false
			}
			return err
		}
		records = pending
		pending = nil
		if len(records) == 0 {
			historyReady = true
			deliveryMutex.Unlock()
			if historyOnly {
				if _, err = client.Write([]byte(RES_END)); err != nil {
					return err
				}
				return client.Close()
			}
			return nil
		}
		deliveryMutex.Unlock()
	}
}

// Fallback of "END" command, implements handler interface
func (*END) Fallback(client *SeedLinkClient, provider SeedLinkProvider, consumer SeedLinkConsumer, args ...string) {
	client.Close()
}

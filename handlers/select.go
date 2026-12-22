package handlers

import (
	"strings"
)

type SELECT struct{}

// Callback of "SELECT <...>" command, implements handler interface
func (*SELECT) Callback(client *SeedLinkClient, provider SeedLinkProvider, consumer SeedLinkConsumer, args ...string) error {
	if len(args) != 1 {
		_, err := client.Write([]byte(RES_ERR))
		return err
	}

	var channel SeedLinkChannel
	locationAndChannel := args[0]
	if selector, subtype, found := strings.Cut(locationAndChannel, "."); found {
		if selector == "" || subtype == "" || strings.Contains(subtype, ".") {
			_, err := client.Write([]byte(RES_ERR))
			return err
		}
		locationAndChannel = selector
		channel.ChannelType = subtype
	}

	// A leading ! excludes matching streams.
	negation := ""
	if rest, found := strings.CutPrefix(locationAndChannel, "!"); found {
		negation, locationAndChannel = "!", rest
	}
	if !validCode(locationAndChannel, "?*_-") {
		_, err := client.Write([]byte(RES_ERR))
		return err
	}
	switch len(locationAndChannel) {
	case 3:
		// Without a location the selector matches any advertised location.
		// client.Location is only used for providers advertising no streams.
		if client.Location == "" {
			client.Location = "00"
		}
		channel.ChannelName = negation + locationAndChannel
	case 5:
		channel.Location = locationAndChannel[:2]
		if negation == "" {
			client.Location = channel.Location
		}
		channel.ChannelName = negation + locationAndChannel[2:5]
	default:
		_, err := client.Write([]byte(RES_ERR))
		return err
	}
	client.Channels = append(client.Channels, channel)

	_, err := client.Write([]byte(RES_OK))
	return err
}

// Fallback of "SELECT <...>" command, implements handler interface
func (*SELECT) Fallback(client *SeedLinkClient, provider SeedLinkProvider, consumer SeedLinkConsumer, args ...string) {
	client.Close()
}

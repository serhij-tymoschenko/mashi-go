package discord

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"mashi-go/data/models/mappers"
	"mashi-go/data/network/dto"
	"mashi-go/utils/config/constants"
	"mashi-go/utils/helpers/network"
)

const (
	mashersURL       = "https://mash-it.io/mashers"
	notifyIpfsRetry  = 5
	maxEmbedFieldLen = 1024 // Discord rejects the whole message if a field value is longer
)

// Notify announces a release (or an approval) in the background.
func (b *Bot) Notify(n dto.NotifyDto, isRelease bool) {
	b.goTask("Notify", func(ctx context.Context) {
		if err := b.notify(ctx, n, isRelease); err != nil {
			log.Printf("Notify failed for %s: %v", n.DocID, err)
			b.report(fmt.Sprintf("Notify: %v for %s", err, n.DocID))
		}
	})
}

func (b *Bot) notify(ctx context.Context, n dto.NotifyDto, isRelease bool) error {
	channelID, roleID := sf(constants.ApprovalsChannelId), sf(constants.ApprovalsRoleId)
	if isRelease {
		channelID, roleID = sf(constants.ReleasesChannelId), sf(constants.ReleasesRoleId)
	}

	embed := notifyEmbed(n, isRelease)
	msg := &discordgo.MessageSend{
		Content:         "<@&" + roleID + ">",
		Embeds:          []*discordgo.MessageEmbed{embed},
		AllowedMentions: &discordgo.MessageAllowedMentions{Roles: []string{roleID}},
	}

	// Attach the image if we have it; otherwise the embed keeps the gateway URL.
	if data, filename := b.notifyImage(ctx, n); data != nil {
		embed.Image = &discordgo.MessageEmbedImage{URL: "attachment://" + filename}
		msg.Files = []*discordgo.File{{Name: filename, Reader: bytes.NewReader(data)}}
	} else {
		log.Printf("No image bytes for docId=%s, falling back to gateway URL", n.DocID)
		b.report(fmt.Sprintf("Notify: image fetch failed for %s (%s), used gateway fallback", n.DocID, n.Title))
	}

	_, err := b.s.ChannelMessageSendComplex(channelID, msg)
	return err
}

// notifyImage returns a generated GIF if any asset is animated, else the static composite.
// It returns nil if neither could be obtained or the result is too large to upload.
func (b *Bot) notifyImage(ctx context.Context, n dto.NotifyDto) ([]byte, string) {
	fits := func(data []byte) bool { return int64(len(data)) <= int64(constants.MaxUploadBytes) }

	animated, err := b.anim.IsAnimated(ctx, n)
	if err != nil {
		log.Printf("anim detection failed for %s: %v", n.DocID, err)
	}
	if animated {
		data, err := b.balancer.QueueAnim(ctx, n)
		switch {
		case err != nil:
			log.Printf("animation failed for %s: %v", n.DocID, err)
		case !fits(data):
			log.Printf("animation for %s is too large (%d bytes)", n.DocID, len(data))
		default:
			return data, "embed_image.gif"
		}
	}

	data, err := b.ipfs.GetImageSrc(ctx, n.Assets.Composite, notifyIpfsRetry)
	if err != nil {
		log.Printf("composite fetch failed for %s: %v", n.DocID, err)
		return nil, ""
	}
	if !fits(data) {
		return nil, ""
	}
	return data, "embed_image.png"
}

// notifyEmbed builds the announcement embed. Its image is the composite's gateway URL.
func notifyEmbed(n dto.NotifyDto, isRelease bool) *discordgo.MessageEmbed {
	link := mashersURL
	details := "Artist: " + n.ArtistName
	if isRelease && n.Listing != nil {
		l := n.Listing
		link += "?listing=" + url.QueryEscape(fmt.Sprint(l.ListingID))
		details = fmt.Sprintf("Artist: %s\nPrice: %v USDC\nMax Supply: %v\nMax Per-Wallet: %v",
			n.ArtistName, l.PriceMatic, l.MaxSupply, l.MaxPerWallet)
	}

	fields := []*discordgo.MessageEmbedField{{Name: "Details", Value: details}}

	// Asset links in two inline columns, three per line.
	if links := mappers.GetAssetLinks(n); len(links) > 0 {
		half := (len(links) + 1) / 2
		for idx, col := range [][]string{links[:half], links[half:]} {
			if len(col) == 0 {
				continue
			}
			name := "Assets"
			if idx > 0 {
				name = "Assets (cont.)"
			}
			fields = append(fields, &discordgo.MessageEmbedField{
				Name:   name,
				Value:  truncate(joinRows(col, 3), maxEmbedFieldLen),
				Inline: true,
			})
		}
	}

	return &discordgo.MessageEmbed{
		Title:  n.Title,
		URL:    link,
		Color:  0x00FF00, // green
		Image:  &discordgo.MessageEmbedImage{URL: network.FormatURL(n.Assets.Composite)},
		Fields: fields,
		Footer: &discordgo.MessageEmbedFooter{Text: "© 2026 mash-it x " + n.ArtistName},
	}
}

// joinRows joins items perRow to a line with " · ", lines with "\n".
func joinRows(items []string, perRow int) string {
	var rows []string
	for start := 0; start < len(items); start += perRow {
		end := min(start+perRow, len(items))
		rows = append(rows, strings.Join(items[start:end], " · "))
	}
	return strings.Join(rows, "\n")
}

func truncate(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes-1]) + "…"
}

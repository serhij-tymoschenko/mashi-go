package discord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/bwmarrin/discordgo"

	"mashi-go/data/db/daos"
	"mashi-go/data/models/download"
	"mashi-go/data/models/img"
	"mashi-go/services/balancer"
	"mashi-go/utils/config/constants"
)

var mashupCommands = []*discordgo.ApplicationCommand{
	{
		Name:         "mashi",
		Description:  "Generates mashup",
		DMPermission: ptr(true),
		Options: []*discordgo.ApplicationCommandOption{{
			Type:        discordgo.ApplicationCommandOptionString,
			Name:        "image",
			Description: "Image type",
			Choices: []*discordgo.ApplicationCommandOptionChoice{
				{Name: "PNG", Value: "PNG"},
				{Name: "GIF", Value: "GIF"},
			},
		}},
	},
	{
		Name:         "delete_mashup",
		Description:  "Deletes mashup",
		DMPermission: ptr(true),
		Options: []*discordgo.ApplicationCommandOption{{
			Type:        discordgo.ApplicationCommandOptionString,
			Name:        "msg_id",
			Description: "Message id on right click",
			Required:    true,
		}},
	},
}

// errTooLarge means the image was still too big for Discord at the smallest resolution.
var errTooLarge = errors.New("mashup is too large to upload")

// resolutionsFor lists the resolutions to try, best first. PNGs have only one.
func resolutionsFor(dt download.Type) []img.Res {
	if dt == download.Png {
		return []img.Res{img.Normal}
	}
	return []img.Res{img.Normal, img.Medium, img.Small}
}

func mashupFile(dt download.Type, data []byte) *discordgo.File {
	if dt == download.Png {
		return &discordgo.File{Name: "composite.png", ContentType: "image/png", Reader: bytes.NewReader(data)}
	}
	return &discordgo.File{Name: "composite.gif", ContentType: "image/gif", Reader: bytes.NewReader(data)}
}

func mashupEmbed(title, filename string) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title:  title,
		Color:  randomColor(),
		Image:  &discordgo.MessageEmbedImage{URL: "attachment://" + filename},
		Footer: &discordgo.MessageEmbedFooter{Text: footerText},
	}
}

// uploadBestFit renders the wallet's mashup at the best resolution Discord accepts and sends it.
// A render over MaxUploadBytes, or a 413 from Discord, moves on to the next resolution.
func (b *Bot) uploadBestFit(
	ctx context.Context,
	wallet string,
	dt download.Type,
	send func(file *discordgo.File) (*discordgo.Message, error),
) (*discordgo.Message, error) {
	resolutions := resolutionsFor(dt)
	for idx, res := range resolutions {
		last := idx == len(resolutions)-1

		c, err := b.balancer.QueueComposite(ctx, wallet, res, dt)
		if err != nil {
			return nil, err
		}
		if c.Length > int64(constants.MaxUploadBytes) && !last {
			continue
		}

		msg, err := send(mashupFile(dt, c.Bytes))
		if err == nil {
			return msg, nil
		}
		if restStatus(err) != http.StatusRequestEntityTooLarge {
			return nil, err
		}
		if last {
			return nil, errTooLarge
		}
	}
	return nil, errTooLarge
}

func (b *Bot) handleMashi(ctx context.Context, i *discordgo.InteractionCreate) {
	user := interactionUser(i)
	dt := download.Png
	if v, _ := optionString(i, "image"); v == "GIF" {
		dt = download.Gif
	}

	// Acknowledge first: anything slow (DB, HTTP) must come after this.
	if err := b.deferReply(i, false); err != nil {
		// 404 "Unknown interaction": the 3 s window was missed or another instance already acked it.
		log.Printf("/mashi: could not defer (status %d): %v", restStatus(err), err)
		return
	}

	fail := func(err error) {
		b.report(fmt.Sprintf("/mashi: %v", err))
		b.reply(i, "Something went wrong")
	}

	id, err := userID(user)
	if err != nil {
		fail(err)
		return
	}

	wallet, err := b.users.GetWallet(ctx, id)
	if errors.Is(err, daos.ErrNotFound) {
		// The defer was public, so replace the loading message with an ephemeral hint.
		_ = b.s.InteractionResponseDelete(i.Interaction)
		_, _ = b.s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
			Content: "Please use /connect_wallet command",
			Flags:   discordgo.MessageFlagsEphemeral,
		})
		return
	}
	if err != nil {
		fail(err)
		return
	}

	title := displayName(user) + "'s mashup"
	msg, err := b.uploadBestFit(ctx, wallet, dt, func(file *discordgo.File) (*discordgo.Message, error) {
		embeds := []*discordgo.MessageEmbed{mashupEmbed(title, file.Name)}
		return b.s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
			Embeds: &embeds,
			Files:  []*discordgo.File{file},
		})
	})
	switch {
	case err == nil:
	case errors.Is(err, balancer.ErrNoMashup):
		b.reply(i, "You don't have a mashup yet")
		return
	case errors.Is(err, errTooLarge):
		b.reply(i, "Your mashup is too large to upload to Discord")
		return
	case restStatus(err) == http.StatusNotFound:
		// Interaction expired or token invalid: there is nothing left to respond to.
		log.Printf("/mashi: interaction expired: %v", err)
		return
	default:
		fail(err)
		return
	}

	if err := b.s.MessageReactionAdd(msg.ChannelID, msg.ID, "🔥"); err != nil {
		log.Printf("/mashi: add reaction: %v", err)
	}
}

func (b *Bot) handleDeleteMashup(ctx context.Context, i *discordgo.InteractionCreate) {
	msgID, _ := optionString(i, "msg_id")
	if err := b.deferReply(i, true); err != nil {
		log.Printf("/delete_mashup: could not defer: %v", err)
		return
	}

	msg, err := b.s.ChannelMessage(i.ChannelID, strings.TrimSpace(msgID))
	if err != nil {
		if s := restStatus(err); s == http.StatusNotFound || s == http.StatusBadRequest {
			b.reply(i, "Message not found in this channel")
			return
		}
		log.Printf("/delete_mashup: %v", err)
		b.reply(i, "Something went wrong")
		return
	}

	// Only the bot's own messages are mashups.
	if msg.Author == nil || b.s.State.User == nil || msg.Author.ID != b.s.State.User.ID {
		b.reply(i, "That message is not a mashup")
		return
	}

	user := interactionUser(i)
	if mashupOwner(msg) != user.ID && !b.isStaff(i, user) {
		b.reply(i, "You are not allowed to delete that mashup")
		return
	}

	if err := b.s.ChannelMessageDelete(msg.ChannelID, msg.ID); err != nil {
		log.Printf("/delete_mashup: %v", err)
		b.reply(i, "Something went wrong")
		return
	}
	b.reply(i, "Mashup was deleted")
}

// mashupOwner returns the ID of the user whose /mashi produced msg, or "" if it was not a command reply.
func mashupOwner(msg *discordgo.Message) string {
	if msg.InteractionMetadata != nil && msg.InteractionMetadata.User != nil {
		return msg.InteractionMetadata.User.ID
	}
	if msg.Interaction != nil && msg.Interaction.User != nil {
		return msg.Interaction.User.ID
	}
	return ""
}

// isStaff reports whether the user may delete any mashup: an admin, a message manager or the
// guild owner. There is no staff in a DM.
func (b *Bot) isStaff(i *discordgo.InteractionCreate, user *discordgo.User) bool {
	if i.GuildID == "" || i.Member == nil {
		return false
	}
	// Member.Permissions holds the member's computed permissions in this channel.
	if i.Member.Permissions&(discordgo.PermissionAdministrator|discordgo.PermissionManageMessages) != 0 {
		return true
	}
	g, err := b.s.State.Guild(i.GuildID)
	if err != nil {
		if g, err = b.s.Guild(i.GuildID); err != nil {
			return false
		}
	}
	return g.OwnerID == user.ID
}

// SendMashup posts the wallet owner's mashup to the mashups channel in the background.
func (b *Bot) SendMashup(dt download.Type, wallet string) {
	b.goTask("SendMashup", func(ctx context.Context) {
		_ = b.PostMashup(ctx, dt, wallet)
	})
}

// PostMashup posts the wallet owner's mashup to the mashups channel and returns when it is sent.
// It does nothing if the wallet is not linked to a Discord user. Errors are also reported to the
// test channel.
func (b *Bot) PostMashup(ctx context.Context, dt download.Type, wallet string) error {
	err := b.postMashup(ctx, dt, wallet)
	if err != nil {
		log.Printf("PostMashup failed for %s: %v", wallet, err)
		b.report(fmt.Sprintf("Mashup: %v for wallet %s", err, wallet))
	}
	return err
}

func (b *Bot) postMashup(ctx context.Context, dt download.Type, wallet string) error {
	id, err := b.users.GetIDByWallet(ctx, wallet)
	if errors.Is(err, daos.ErrNotFound) {
		return nil // wallet not linked to a Discord user
	}
	if err != nil {
		return err
	}
	user, err := b.s.User(sf(id))
	if err != nil {
		return fmt.Errorf("get user %d: %w", id, err)
	}

	channelID := sf(constants.MashupChannelId)
	title := displayName(user) + "'s mashup"

	msg, err := b.uploadBestFit(ctx, wallet, dt, func(file *discordgo.File) (*discordgo.Message, error) {
		return b.s.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
			Embeds: []*discordgo.MessageEmbed{mashupEmbed(title, file.Name)},
			Files:  []*discordgo.File{file},
		})
	})
	if err != nil {
		return err
	}

	if err := b.s.MessageReactionAdd(msg.ChannelID, msg.ID, "🔥"); err != nil {
		log.Printf("PostMashup: add reaction: %v", err)
	}
	return nil
}

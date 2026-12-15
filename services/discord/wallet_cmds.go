package discord

import (
	"context"
	"errors"
	"log"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"

	"mashi-go/data/db/daos"
)

const walletConnectURL = "https://katzemon.com/wallet/connect/"

var walletCommands = []*discordgo.ApplicationCommand{
	{
		Name:         "connect_wallet",
		Description:  "Connect wallet",
		DMPermission: ptr(true),
	},
	{
		Name:         "disconnect_wallet",
		Description:  "Disconnect wallet",
		DMPermission: ptr(true),
	},
	{
		Name:         "resolve_wallet",
		Description:  "Resolves wallet by Discord ID",
		DMPermission: ptr(true),
		Options: []*discordgo.ApplicationCommandOption{{
			Type:        discordgo.ApplicationCommandOptionString,
			Name:        "discord_id",
			Description: "Discord id on user right click",
			Required:    true,
		}},
	},
}

func (b *Bot) handleConnectWallet(ctx context.Context, i *discordgo.InteractionCreate) {
	if err := b.deferReply(i, true); err != nil {
		log.Printf("/connect_wallet: could not defer: %v", err)
		return
	}
	user := interactionUser(i)
	id, err := userID(user)
	if err != nil {
		log.Printf("/connect_wallet: %v", err)
		b.reply(i, "Something went wrong")
		return
	}

	_, err = b.users.GetWallet(ctx, id)
	switch {
	case err == nil:
		b.reply(i, "Wallet already connected")
	case errors.Is(err, daos.ErrNotFound):
		b.reply(i, "Connect here: "+walletConnectURL+user.ID)
	default:
		log.Printf("/connect_wallet: %v", err)
		b.reply(i, "Something went wrong")
	}
}

func (b *Bot) handleDisconnectWallet(ctx context.Context, i *discordgo.InteractionCreate) {
	if err := b.deferReply(i, true); err != nil {
		log.Printf("/disconnect_wallet: could not defer: %v", err)
		return
	}
	id, err := userID(interactionUser(i))
	if err == nil {
		err = b.users.DisconnectWallet(ctx, id)
	}
	if err != nil {
		log.Printf("/disconnect_wallet: %v", err)
		b.reply(i, "Something went wrong")
		return
	}
	b.reply(i, "Wallet disconnected")
}

func (b *Bot) handleResolveWallet(ctx context.Context, i *discordgo.InteractionCreate) {
	if err := b.deferReply(i, true); err != nil {
		log.Printf("/resolve_wallet: could not defer: %v", err)
		return
	}

	// Defaults to the caller if the option is missing.
	idStr := interactionUser(i).ID
	if v, ok := optionString(i, "discord_id"); ok {
		idStr = strings.TrimSpace(v)
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		b.reply(i, "Invalid Discord ID")
		return
	}

	wallet, err := b.users.GetWallet(ctx, id)
	switch {
	case err == nil:
		b.reply(i, wallet)
	case errors.Is(err, daos.ErrNotFound):
		b.reply(i, "Wallet not found")
	default:
		log.Printf("/resolve_wallet: %v", err)
		b.reply(i, "Something went wrong")
	}
}

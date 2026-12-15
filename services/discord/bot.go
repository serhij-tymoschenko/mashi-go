package discord

import (
	"context"
	"errors"
	"fmt"
	"log"
	"mashi-go/services/detector"
	"math/rand/v2"
	"runtime/debug"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"mashi-go/data/db/daos"
	"mashi-go/data/network/apis"
	"mashi-go/services/balancer"
	"mashi-go/utils/config/constants"
)

const (
	// Interaction tokens are valid for 15 minutes; stop a little earlier.
	interactionTimeout = 14 * time.Minute
	// Upper bound for background jobs (notifications, mashup posts).
	taskTimeout = 10 * time.Minute

	footerText = "© 2026 mash-it"
)

type commandHandler func(ctx context.Context, i *discordgo.InteractionCreate)

// Bot is the Discord bot: slash commands plus the notification and mashup posts.
type Bot struct {
	s        *discordgo.Session
	ipfs     *apis.IpfsApi
	users    *daos.UserDao
	anim     *detector.AnimDetector
	balancer *balancer.ImageBalancer

	commands []*discordgo.ApplicationCommand
	handlers map[string]commandHandler

	ctx    context.Context // cancelled by Close
	cancel context.CancelFunc
	wg     sync.WaitGroup // running handlers and background tasks
}

func New(
	token string,
	ipfs *apis.IpfsApi,
	users *daos.UserDao,
	anim *detector.AnimDetector,
	imageBalancer *balancer.ImageBalancer,
) (*Bot, error) {
	s, err := discordgo.New("Bot " + token)
	if err != nil {
		return nil, fmt.Errorf("discord: %w", err)
	}
	s.Identify.Intents = discordgo.IntentsGuilds |
		discordgo.IntentsGuildMembers |
		discordgo.IntentsGuildMessageReactions

	ctx, cancel := context.WithCancel(context.Background())
	b := &Bot{
		s:        s,
		ipfs:     ipfs,
		users:    users,
		anim:     anim,
		balancer: imageBalancer,
		ctx:      ctx,
		cancel:   cancel,
	}

	b.commands = append(append([]*discordgo.ApplicationCommand{}, mashupCommands...), walletCommands...)
	b.handlers = map[string]commandHandler{
		"mashi":             b.handleMashi,
		"delete_mashup":     b.handleDeleteMashup,
		"connect_wallet":    b.handleConnectWallet,
		"disconnect_wallet": b.handleDisconnectWallet,
		"resolve_wallet":    b.handleResolveWallet,
	}
	return b, nil
}

// Start connects to the gateway. Commands are registered once the session is ready.
func (b *Bot) Start() error {
	b.s.AddHandlerOnce(b.onReady)
	b.s.AddHandler(b.onInteraction)
	if err := b.s.Open(); err != nil {
		return fmt.Errorf("discord: open session: %w", err)
	}
	return nil
}

// Close cancels running work, disconnects and waits for handlers and tasks to finish.
func (b *Bot) Close() error {
	b.cancel()
	err := b.s.Close()
	b.wg.Wait()
	return err
}

func (b *Bot) onReady(s *discordgo.Session, r *discordgo.Ready) {
	log.Printf("discord: logged in as %s", r.User.Username)
	// Creating a global command with an existing name updates it, like Kord's createGlobalChatInputCommand.
	for _, cmd := range b.commands {
		if _, err := s.ApplicationCommandCreate(r.Application.ID, "", cmd); err != nil {
			log.Printf("discord: register /%s: %v", cmd.Name, err)
		}
	}
}

// onInteraction dispatches slash commands. discordgo calls each handler in its own goroutine.
func (b *Bot) onInteraction(_ *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionApplicationCommand {
		return
	}
	name := i.ApplicationCommandData().Name
	h, ok := b.handlers[name]
	if !ok {
		return
	}

	b.wg.Add(1)
	defer b.wg.Done()
	defer recoverPanic("/" + name)

	ctx, cancel := context.WithTimeout(b.ctx, interactionTimeout)
	defer cancel()
	h(ctx, i)
}

// goTask runs f in the background with the bot's lifetime and a timeout.
func (b *Bot) goTask(name string, f func(ctx context.Context)) {
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer recoverPanic(name)
		ctx, cancel := context.WithTimeout(b.ctx, taskTimeout)
		defer cancel()
		f(ctx)
	}()
}

func recoverPanic(where string) {
	if r := recover(); r != nil {
		log.Printf("discord: panic in %s: %v\n%s", where, r, debug.Stack())
	}
}

// report posts an error to the test channel. It never fails.
func (b *Bot) report(msg string) {
	if utf8.RuneCountInString(msg) > 1900 {
		msg = string([]rune(msg)[:1900])
	}
	if _, err := b.s.ChannelMessageSend(sf(constants.TestChannelId), msg); err != nil {
		log.Printf("discord: report to test channel failed: %v", err)
	}
}

// ---- interaction helpers ----

// deferReply acknowledges the interaction. Discord allows 3 seconds, so call it before anything slow.
func (b *Bot) deferReply(i *discordgo.InteractionCreate, ephemeral bool) error {
	data := &discordgo.InteractionResponseData{}
	if ephemeral {
		data.Flags = discordgo.MessageFlagsEphemeral
	}
	return b.s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: data,
	})
}

// reply replaces the deferred response with text. Errors are logged, not returned.
func (b *Bot) reply(i *discordgo.InteractionCreate, content string) {
	if _, err := b.s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &content}); err != nil {
		log.Printf("discord: reply to /%s failed: %v", i.ApplicationCommandData().Name, err)
	}
}

// interactionUser returns the invoking user, in a guild or a DM.
func interactionUser(i *discordgo.InteractionCreate) *discordgo.User {
	if i.Member != nil && i.Member.User != nil {
		return i.Member.User
	}
	return i.User
}

func userID(u *discordgo.User) (int64, error) {
	return strconv.ParseInt(u.ID, 10, 64)
}

func displayName(u *discordgo.User) string {
	if u.GlobalName != "" {
		return u.GlobalName
	}
	return u.Username
}

func optionString(i *discordgo.InteractionCreate, name string) (string, bool) {
	for _, o := range i.ApplicationCommandData().Options {
		if o.Name == name && o.Type == discordgo.ApplicationCommandOptionString {
			return o.StringValue(), true
		}
	}
	return "", false
}

// restStatus returns the HTTP status of a Discord REST error, or 0.
func restStatus(err error) int {
	var restErr *discordgo.RESTError
	if errors.As(err, &restErr) && restErr.Response != nil {
		return restErr.Response.StatusCode
	}
	return 0
}

// sf formats a numeric Discord ID (snowflake) as discordgo expects it.
func sf(id int64) string { return strconv.FormatInt(id, 10) }

func randomColor() int { return rand.IntN(0xFFFFFF) }

func ptr[T any](v T) *T { return &v }

package constants

import (
	"log"
	"os"

	"github.com/joho/godotenv"
)

// IDs are known at compile time, so const is fine.
const (
	ReleasesChannelId  = 1517570340128161813
	ApprovalsChannelId = 1471544962632913181
	TestChannelId      = 1428716774035030109
	MashupChannelId    = 1419703061991133204

	ReleasesRoleId  = 1420043943319437312
	ApprovalsRoleId = 1471545011437830301

	// Image
	DefaultImageWidth  = 552
	DefaultImageHeight = 736
	DefaultTraitWidth  = 380
	DefaultTraitHeight = 600

	// PlaybackFps GIF
	PlaybackFps           = 15.0
	MinDurSec             = 5.0
	GifsicleLossy         = "80"
	GifsicleOptimizeLevel = "-O3"

	// Base
	MashitBaseUrl   = "https://avatar-artists-guild.web.app"
	IpfsGatewayBase = "https://round-peach-hippopotamus.myfilebase.com"

	// Limit
	MaxIpfsRequests = 4
	MaxGenerations  = 4
	MaxCaptureTabs  = 6
	MaxTabs         = 24
	IpfsRetries     = 5

	// Discord
	MaxUploadBytes = int(24.5 * 1024 * 1024)
)

// Secrets come from the environment, so they must be var.
var (
	DiscordToken     string
	MashitApiKey     string
	ServerPort       string
	PostgresUser     string
	PostgresPassword string
	PostgresUri      string
)

func init() {
	// Missing .env is fine (e.g. in Docker, where env vars are passed in).
	_ = godotenv.Load()

	DiscordToken = mustEnv("DISCORD_TOKEN")
	MashitApiKey = mustEnv("MASHIT_API_KEY")
	ServerPort = mustEnv("SERVER_PORT")
	PostgresUser = mustEnv("POSTGRES_USER")
	PostgresPassword = mustEnv("POSTGRES_PASSWORD")
	PostgresUri = mustEnv("POSTGRES_URI")
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("missing required environment variable: %s", key)
	}
	return v
}

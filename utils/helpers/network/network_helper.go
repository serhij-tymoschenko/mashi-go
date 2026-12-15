package network

import (
	"mashi-go/utils/config/constants"
	"strings"
)

func FormatURL(rawURL string) string {
	formatted := strings.ReplaceAll(rawURL, "ipfs://", constants.IpfsGatewayBase+"/ipfs/")
	return strings.ReplaceAll(formatted, "https://ipfs.io/", constants.IpfsGatewayBase+"/")
}

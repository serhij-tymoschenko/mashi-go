package mappers

import (
	"fmt"
	"mashi-go/data/models/mashup"
	"mashi-go/data/network/dto"
	"mashi-go/utils/helpers/network"
	"strings"
)

func GetAssets(notify dto.NotifyDto) []mashup.Asset {
	assets := []struct {
		key   string
		value *string
	}{
		{"eyes", &notify.Assets.Eyes},
		{"head", &notify.Assets.Head},
		{"upper", &notify.Assets.Upper},
		{"bottom", &notify.Assets.Bottom},
		{"cape", notify.Assets.Cape},
		{"hair_back", notify.Assets.HairBack},
		{"hair_front", notify.Assets.HairFront},
		{"hat", notify.Assets.Hat},
		{"left_accessory", notify.Assets.LeftAccessory},
		{"right_accessory", notify.Assets.RightAccessory},
		{"background", &notify.Assets.Background},
	}

	result := make([]mashup.Asset, 0, len(assets))

	for _, asset := range assets {
		if asset.value != nil && strings.TrimSpace(*asset.value) != "" {
			result = append(result, mashup.Asset{
				Name:  asset.key,
				Image: *asset.value,
			})
		}
	}

	return result
}

func GetAssetLinks(notify dto.NotifyDto) []string {
	assets := []struct {
		key   string
		value *string
	}{
		{"eyes", &notify.Assets.Eyes},
		{"head", &notify.Assets.Head},
		{"upper", &notify.Assets.Upper},
		{"bottom", &notify.Assets.Bottom},
		{"cape", notify.Assets.Cape},
		{"hair_back", notify.Assets.HairBack},
		{"hair_front", notify.Assets.HairFront},
		{"hat", notify.Assets.Hat},
		{"left_acc", notify.Assets.LeftAccessory},
		{"right_acc", notify.Assets.RightAccessory},
		{"background", &notify.Assets.Background},
	}

	result := make([]string, 0, len(assets))

	for _, asset := range assets {
		if asset.value != nil && strings.TrimSpace(*asset.value) != "" {
			result = append(result, fmt.Sprintf(
				"[%s](%s)",
				asset.key,
				network.FormatURL(*asset.value),
			))
		}
	}

	return result
}

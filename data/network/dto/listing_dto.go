package dto

import "encoding/json"

type NotifyDto struct {
	Title        string      `json:"title"`
	ArtistName   string      `json:"artistName"`
	ArtistWallet string      `json:"artistWallet"`
	DocID        string      `json:"docId"`
	ApprovalURL  string      `json:"approvalUrl"`
	TokenURI     string      `json:"tokenURI"`
	Assets       AssetsDto   `json:"assets"`
	Listing      *ListingDto `json:"listing,omitempty"`
}

type AssetsDto struct {
	Composite      string  `json:"composite"`
	Eyes           string  `json:"eyes"`
	Head           string  `json:"head"`
	Upper          string  `json:"upper"`
	Bottom         string  `json:"bottom"`
	Cape           *string `json:"cape,omitempty"`
	HairBack       *string `json:"hair_back,omitempty"`
	HairFront      *string `json:"hair_front,omitempty"`
	Hat            *string `json:"hat,omitempty"`
	LeftAccessory  *string `json:"left_accessory,omitempty"`
	RightAccessory *string `json:"right_accessory,omitempty"`
	Background     string  `json:"background"`
}

type ListingDto struct {
	ListingID    string  `json:"listingId"`
	Marketplace  string  `json:"marketplace"`
	PriceMatic   float64 `json:"priceMatic"`
	MaxSupply    int     `json:"maxSupply"`
	MaxPerWallet int     `json:"maxPerWallet"`
}

func (l *ListingDto) UnmarshalJson(data []byte) error {
	type plain ListingDto // avoids infinite recursion
	p := plain{MaxSupply: -1, MaxPerWallet: -1}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*l = ListingDto(p)
	return nil
}

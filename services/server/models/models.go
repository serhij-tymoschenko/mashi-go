package models

type HistoryItemResponse struct {
	ID        string `json:"id"`
	Wallet    string `json:"wallet"`
	ImageURL  string `json:"imageUrl"`
	Timestamp string `json:"timestamp"`
	ImageType string `json:"imageType"`
}

type HistoryPageResponse struct {
	Items       []HistoryItemResponse `json:"items"`
	HasNextPage bool                  `json:"hasNextPage"`
}

type WalletConnectRequest struct {
	Address   string            `json:"address" binding:"required"`
	Params    map[string]string `json:"params"`
	Message   *string           `json:"message"`
	Signature *string           `json:"signature"`
}

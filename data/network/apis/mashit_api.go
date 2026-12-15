package apis

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mashi-go/data/network/dto"
	"mashi-go/utils/config/constants"
	"net/http"
	"net/url"
	"strings"
)

type MashitApi struct {
	client *http.Client
}

func NewMashitApi(client *http.Client) *MashitApi {
	return &MashitApi{client: client}
}

func (a *MashitApi) GetMashup(ctx context.Context, wallet string) (*dto.MashupDto, error) {
	q := url.Values{}
	q.Set("wallet", wallet)
	endpoint := constants.MashitBaseUrl + "/api/mashers/latest?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("fetching mashup for wallet %s: %w", wallet, err)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching mashup for wallet %s: %w", wallet, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading mashup body for wallet %s: %w", wallet, err)
	}

	if strings.Contains(string(body), "No mashups found") {
		return nil, nil
	}

	var dto dto.MashupDto
	if err := json.Unmarshal(body, &dto); err != nil {
		return nil, fmt.Errorf("decoding mashup for wallet %s: %w", wallet, err)
	}
	return &dto, nil
}

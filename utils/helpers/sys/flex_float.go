package sys

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// FlexFloat accepts a JSON number or a numeric string ("12.5"). null and "" leave it unchanged.
type FlexFloat float64

func (f *FlexFloat) UnmarshalJSON(b []byte) error {
	s, skip, err := flexText(b)
	if err != nil || skip {
		return err
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = FlexFloat(v)
	return nil
}

// FlexInt accepts a JSON number or a numeric string ("100"). null and "" leave it unchanged.
type FlexInt int

func (i *FlexInt) UnmarshalJSON(b []byte) error {
	s, skip, err := flexText(b)
	if err != nil || skip {
		return err
	}
	v, err := strconv.ParseFloat(s, 64) // also accepts "100.0"
	if err != nil {
		return err
	}
	*i = FlexInt(v)
	return nil
}

// FlexString accepts a JSON string or a number (123 -> "123"). null leaves it unchanged.
type FlexString string

func (s *FlexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = FlexString(v)
		return nil
	}
	*s = FlexString(b)
	return nil
}

// flexText returns the number as text, from either a JSON number or a JSON string.
// skip is true for null and empty strings.
func flexText(b []byte) (s string, skip bool, err error) {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		return "", true, nil
	}
	if len(b) > 0 && b[0] == '"' {
		if err := json.Unmarshal(b, &s); err != nil {
			return "", false, err
		}
		s = strings.TrimSpace(s)
		return s, s == "", nil
	}
	return string(b), false, nil
}

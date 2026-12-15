package img

type ImageDetails struct {
	Name      *string
	Data      []byte
	ImageType ImageType
	MimeType  *string
}

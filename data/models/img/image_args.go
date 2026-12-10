package img

type Args struct {
	ImageWidth  int
	ImageHeight int
	TraitWidth  int
	TraitHeight int
}

type Res int

const (
	Normal Res = iota
	MEDIUM
	SMALL
)

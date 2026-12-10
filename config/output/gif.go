package output

import "mashi-go/data/models/img"

var NormalGif = img.Args{
	ImageWidth:  int(552 * 1.5),
	ImageHeight: int(736 * 1.5),
	TraitWidth:  int(380 * 1.5),
	TraitHeight: int(600 * 1.5),
}

var SmallGif = img.Args{
	ImageWidth:  552,
	ImageHeight: 736,
	TraitWidth:  380,
	TraitHeight: 600,
}

var XsGif = img.Args{
	ImageWidth:  int(552 * 0.75),
	ImageHeight: int(736 * 0.75),
	TraitWidth:  int(380 * 0.75),
	TraitHeight: int(600 * 0.75),
}

func GifArgs(r img.Res) img.Args {
	switch r {
	case img.Small:
		return SmallGif
	case img.Xs:
		return XsGif
	default:
		return NormalGif
	}
}

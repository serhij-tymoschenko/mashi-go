package io

import (
	"mashi-go/data/models/img"
	"mashi-go/utils/config/constants"
)

var (
	normalArgs = getScaledArgs(1.5)
	mediumArgs = getScaledArgs(1.0)
	smallArgs  = getScaledArgs(0.75)
)

func getScaledArgs(factor float32) img.Args {
	return img.Args{
		ImageWidth:  int(float32(constants.DefaultImageWidth) * factor),
		ImageHeight: int(float32(constants.DefaultImageHeight) * factor),
		TraitWidth:  int(float32(constants.DefaultTraitWidth) * factor),
		TraitHeight: int(float32(constants.DefaultTraitHeight) * factor),
	}
}

func GetImageArgs(r img.Res) img.Args {
	switch r {
	case img.Medium:
		return mediumArgs
	case img.Small:
		return smallArgs
	default:
		return normalArgs
	}
}

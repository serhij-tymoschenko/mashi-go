package server

import "mashi-go/utils/config/constants"

func StartServer() {
	r := SetupRouter()
	r.Run(":" + constants.ServerPort)
}

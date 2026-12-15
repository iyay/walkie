package upkeep

// IsDaemonSwitchWord says whether a first word after "daemon" is a switch command.
func IsDaemonSwitchWord(word string) bool {
	return word == "on" || word == "off" || word == "status"
}

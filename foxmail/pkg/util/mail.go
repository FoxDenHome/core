package util

import "strings"

func MailToDomain(email string) string {
	toSplit := strings.Split(email, "@")
	return strings.ToLower(toSplit[len(toSplit)-1])
}

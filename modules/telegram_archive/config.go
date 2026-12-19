package telegram_archive

import (
	"strconv"
	"strings"
	"time"
)

func ConfigFromEnv(token, adminIDs, apiBaseURL string, pollTimeout time.Duration) Config {
	return Config{Token:strings.TrimSpace(token),AdminIDs:parseAdminIDs(adminIDs),APIBaseURL:strings.TrimSpace(apiBaseURL),PollTimeout:pollTimeout}
}

func parseAdminIDs(raw string)[]int64{
	var ids []int64
	for _,part:=range strings.Split(raw,","){
		if id,err:=strconv.ParseInt(strings.TrimSpace(part),10,64);err==nil&&id>0{ids=append(ids,id)}
	}
	return ids
}

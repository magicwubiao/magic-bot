package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// TimeTool reports the current time, optionally in an IANA timezone.
func TimeTool() Tool {
	return NewFuncTool(
		"current_time",
		"获取当前日期与时间。需要知道今天几号、星期几或换算时区时使用。",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"timezone": {"type": "string", "description": "IANA 时区名，如 Asia/Shanghai；默认服务器本地时区"}
			}
		}`),
		func(_ context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Timezone string `json:"timezone"`
			}
			if err := decodeArgs(args, &in); err != nil {
				return "", err
			}
			now := time.Now()
			if tz := in.Timezone; tz != "" {
				loc, err := time.LoadLocation(tz)
				if err != nil {
					return "", fmt.Errorf("unknown timezone %q", tz)
				}
				now = now.In(loc)
			}
			return fmt.Sprintf("%s（%s）", now.Format("2006-01-02 15:04:05 MST"), now.Weekday()), nil
		},
	)
}

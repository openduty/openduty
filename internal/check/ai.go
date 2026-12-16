package check

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
)

func IsAI(kind string) bool {
	return kind == "langfuse" || kind == "helicone" || kind == "llm"
}

func AITarget(target string) error {
	u, err := url.Parse(target)
	if err != nil || len(target) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(target, "?#") {
		return errors.New("use an HTTPS API base URL without credentials, query or fragment")
	}
	return nil
}

func AIConfig(kind string, c map[string]any) error {
	if kind == "llm" {
		for k, max := range map[string]int{"model": 256, "prompt": 4096, "expect_contains": 512} {
			v, _ := c[k].(string)
			if strings.TrimSpace(v) == "" || len(v) > max {
				return fmt.Errorf("config.%s must be nonblank text up to %d bytes", k, max)
			}
		}
		return nil
	}
	minutes, _ := c["window_minutes"].(float64)
	if minutes < 1 || minutes > 1440 || math.Trunc(minutes) != minutes {
		return errors.New("config.window_minutes must be an integer from 1 to 1440")
	}
	metric, _ := c["metric"].(string)
	if metric != "cost_usd" && metric != "latency_ms" && metric != "spend_ratio" && !(kind == "langfuse" && metric == "tokens") && !(kind == "helicone" && metric == "error_percent") {
		return errors.New("unsupported config.metric for this provider")
	}
	limit, ok := c["threshold"].(float64)
	if !ok || limit < 0 || math.IsNaN(limit) || math.IsInf(limit, 0) || metric == "error_percent" && limit > 100 {
		return errors.New("config.threshold must be a nonnegative maximum (percent up to 100)")
	}
	if metric == "spend_ratio" {
		floor, _ := c["min_spend_usd"].(float64)
		if !(floor > 0) || math.IsInf(floor, 0) {
			return errors.New("spend_ratio requires positive config.min_spend_usd")
		}
	} else if _, ok := c["min_spend_usd"]; ok {
		return errors.New("config.min_spend_usd is only for spend_ratio")
	}
	return nil
}

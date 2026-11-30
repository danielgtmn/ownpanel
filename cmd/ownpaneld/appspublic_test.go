package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestParsePublicAllow(t *testing.T) {
	got, err := parsePublicAllow([]byte("15433 ::/0\n15432 203.0.113.0/24\n15432 10.0.0.0/8\n15432 10.1.0.0/16\n15433 0.0.0.0/0\n15433 2001:db8::/32\n15432 10.0.0.0/8\n"), 15432, 15531)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, a := range got {
		lines = append(lines, fmt.Sprintf("%d %s", a.port, a.prefix))
	}
	want := "15432 10.0.0.0/8,15432 203.0.113.0/24,15433 0.0.0.0/0,15433 ::/0"
	if strings.Join(lines, ",") != want {
		t.Errorf("got %v, want %s", lines, want)
	}
	if got, err := parsePublicAllow(nil, 15432, 15531); err != nil || len(got) != 0 {
		t.Errorf("empty: %v %v", got, err)
	}
	if got, err := parsePublicAllow([]byte("\n"), 15432, 15531); err != nil || len(got) != 0 {
		t.Errorf("empty line: %v %v", got, err)
	}
	var many strings.Builder
	for i := range 65 {
		fmt.Fprintf(&many, "15432 10.0.%d.0/24\n", i)
	}
	for name, data := range map[string]string{
		"outside the range": "15532 10.0.0.0/8\n",
		"an app port":       "20000 10.0.0.0/8\n",
		"host bits":         "15432 10.0.0.1/8\n",
		"no prefix length":  "15432 10.0.0.1\n",
		"zone":              "15432 fe80::%eth0/64\n",
		"mapped":            "15432 ::ffff:10.0.0.0/104\n",
		"padded port":       "015432 10.0.0.0/8\n",
		"two spaces":        "15432  10.0.0.0/8\n",
		"tab":               "15432\t10.0.0.0/8\n",
		"third field":       "15432 10.0.0.0/8 x\n",
		"empty line inside": "15432 10.0.0.0/8\n\n15433 ::/0\n",
		"nft syntax":        "15432 10.0.0.0/8 }; flush ruleset\n",
		"long form":         "15432 2001:0db8::/32\n",
		"too many":          many.String(),
	} {
		if _, err := parsePublicAllow([]byte(data), 15432, 15531); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

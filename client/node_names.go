package main

import (
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type nameTemplate struct {
	Fields    [4]string `json:"fields"`
	Separator string    `json:"separator"`
}

const (
	nameIP     = "节点 IP"
	namePort   = "端口"
	nameFamily = "IPv4/IPv6"
)

var defaultName = nameTemplate{Fields: [4]string{"WARP", nameIP, namePort, nameFamily}, Separator: "-"}
var nameChoices = []string{nameIP, namePort, nameFamily, ""}
var separatorChoices = []string{"-", "_", "空格", "无连接符", "·", "|", "/"}

func separatorLabel(value string) string {
	switch value {
	case " ":
		return "空格"
	case "":
		return "无连接符"
	default:
		return value
	}
}

func separatorValue(label string) string {
	switch label {
	case "空格":
		return " "
	case "无连接符":
		return ""
	default:
		return label
	}
}

func (t nameTemplate) render(host string, port uint16) string {
	parts := make([]string, 0, len(t.Fields))
	for i, field := range t.Fields {
		field = strings.TrimSpace(field)
		if i > 0 {
			switch field {
			case nameIP:
				field = host
			case namePort:
				field = strconv.Itoa(int(port))
			case nameFamily:
				field = "域名"
				if ip, err := netip.ParseAddr(host); err == nil {
					field = "IPv6"
					if ip.Unmap().Is4() {
						field = "IPv4"
					}
				}
			}
		}
		if field != "" {
			parts = append(parts, field)
		}
	}
	if len(parts) == 0 {
		return "WARP"
	}
	return strings.Join(parts, t.Separator)
}

func readNameTemplate(store *deviceStore) nameTemplate {
	if store != nil {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(store.path), "node-name.json"))
		if err == nil {
			var saved struct {
				Fields    []string `json:"fields"`
				Separator *string  `json:"separator"`
			}
			if json.Unmarshal(b, &saved) == nil && len(saved.Fields) == 4 {
				t := nameTemplate{Fields: [4]string(saved.Fields), Separator: "-"}
				if saved.Separator != nil {
					t.Separator = *saved.Separator
				}
				return t
			}
			var legacy []string
			if json.Unmarshal(b, &legacy) == nil && len(legacy) == 4 {
				return nameTemplate{Fields: [4]string(legacy), Separator: "-"}
			}
		}
	}
	return defaultName
}

func saveNameTemplate(store *deviceStore, t nameTemplate) error {
	dir := filepath.Dir(store.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return saveFile(filepath.Join(dir, "node-name.json"), data)
}

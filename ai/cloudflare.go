package ai

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"strings"
	"time"
)

func GenerateAssetTool(vfs WriteFS, pathPrefix, htmlPrefix string, cloudflareUrl, cloudflareKey, minimaxUrl, minimaxKey string) Tool {
	pathPrefix = strings.Trim(pathPrefix, "/")
	presets := map[string]struct {
		Provider           string
		Model, Accept, Ext string
	}{
		// MiniMax
		"image-minimax":  {"minimax", "image-01", "image/png", "png"},
		"speech-minimax": {"minimax", "speech-2.8-hd", "audio/mpeg", "mp3"},
		"music-minimax":  {"minimax", "music-2.6", "audio/mpeg", "mp3"},
	}
	return Func("generate_asset",
		"Generate a .png, .mp3 or .wav asset from a text prompt and save it.\n"+
			"Presets (pick one):\n"+
			// "  image          — flux-1-schnell on Cloudflare, fast & cheap (default)\n"+
			"  image-minimax  — image-01 on MiniMax, high quality\n"+
			// "  speech         — melotts on Cloudflare, cheap tts\n"+
			"  speech-minimax — speech-2.8-hd on MiniMax, high quality tts\n"+
			"  music-minimax  — music-2.6 on MiniMax, full song with optional lyrics\n",
		func(ctx context.Context, req struct {
			Prompt string `doc:"Text prompt (image description, or text to speak)"`
			Path   string `doc:"Destination path including the vfs mount prefix, e.g. app/assets/hero.png"`
			Preset string `doc:"One of the listed presets"`
			Lyrics string `doc:"Song lyrics for music generation (optional, for music-minimax preset)" optional:"true"`
		}) Block {
			p, ok := presets[cmp.Or(req.Preset, "image")]
			if !ok {
				return Error(fmt.Errorf("unknown preset %q", req.Preset), "unknown preset")
			}
			timeout := 60 * time.Second
			if strings.HasPrefix(p.Model, "music") {
				timeout = 120 * time.Second
			} else if strings.HasPrefix(p.Model, "image") && p.Provider == "minimax" {
				timeout = 90 * time.Second
			}
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			var body []byte
			var err error
			var r *http.Request
			var url, key string
			if p.Provider == "cloudflare" {
				url, key = cloudflareUrl, cloudflareKey
				payload := map[string]any{"prompt": req.Prompt, "model": p.Model, "accept": p.Accept}
				body, _ = json.Marshal(payload)
				r, err = http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
			} else {
				url, key = minimaxUrl, minimaxKey
				var payload map[string]any
				if strings.HasPrefix(p.Model, "music") {
					payload = map[string]any{
						"model":         p.Model,
						"prompt":        req.Prompt,
						"output_format": "hex",
					}
					if req.Lyrics != "" {
						payload["lyrics"] = req.Lyrics
						payload["is_instrumental"] = false
					} else {
						payload["is_instrumental"] = true
					}
				} else if strings.HasPrefix(p.Model, "image") {
					payload = map[string]any{"prompt": req.Prompt, "model": p.Model, "response_format": "base64", "aspect_ratio": "1:1"}
				} else if strings.HasPrefix(p.Model, "speech") {
					payload = map[string]any{
						"model":         p.Model,
						"text":          cmp.Or(req.Lyrics, req.Prompt),
						"voice_setting": map[string]any{"voice_id": "English_Graceful_Lady"},
						"output_format": "hex",
					}
				}
				body, _ = json.Marshal(payload)
				endpoint := url + "/v1/image_generation"
				if strings.HasPrefix(p.Model, "speech") {
					endpoint = url + "/v1/t2a_v2"
				} else if strings.HasPrefix(p.Model, "music") {
					endpoint = url + "/v1/music_generation"
				}
				r, err = http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(body))
			}
			if err != nil {
				return Error(err, "request failed")
			}
			r.Header.Set("authorization", "Bearer "+key)
			r.Header.Set("content-type", "application/json")
			resp, err := http.DefaultClient.Do(r)
			if err != nil {
				return Error(err, "request failed")
			}
			defer resp.Body.Close()
			bs, err := io.ReadAll(resp.Body)
			if err != nil {
				return Error(err, "read failed")
			} else if resp.StatusCode != 200 {
				return Error(fmt.Errorf("asset gen %d", resp.StatusCode), "generate failed", string(bs))
			}
			if p.Provider == "minimax" && strings.HasPrefix(p.Model, "image") {
				var result struct {
					Data struct {
						ImageBase64 []string `json:"image_base64"`
					} `json:"data"`
				}
				if err := json.Unmarshal(bs, &result); err != nil {
					return Error(err, "parse failed")
				} else if len(result.Data.ImageBase64) == 0 {
					return Error(fmt.Errorf("no image in response"), "generate failed")
				}
				dec, err := base64.StdEncoding.DecodeString(result.Data.ImageBase64[0])
				if err != nil {
					return Error(err, "decode failed")
				}
				bs = dec
			} else if p.Provider == "minimax" && strings.HasPrefix(p.Model, "music") {
				var result struct {
					Data struct {
						Audio string `json:"audio"`
					} `json:"data"`
				}
				if err := json.Unmarshal(bs, &result); err != nil {
					return Error(err, "parse failed")
				} else if result.Data.Audio == "" {
					return Error(fmt.Errorf("no audio in response"), "generate failed")
				}
				dec, err := hex.DecodeString(result.Data.Audio)
				if err != nil {
					return Error(err, "decode failed")
				}
				bs = dec
			} else if p.Provider == "minimax" && strings.HasPrefix(p.Model, "speech") {
				var result struct {
					Data struct {
						Audio string `json:"audio"`
					} `json:"data"`
				}
				if err := json.Unmarshal(bs, &result); err != nil {
					return Error(err, "parse failed")
				} else if result.Data.Audio == "" {
					return Error(fmt.Errorf("no audio in response"), "generate failed")
				}
				dec, err := hex.DecodeString(result.Data.Audio)
				if err != nil {
					return Error(err, "decode failed")
				}
				bs = dec
			}
			path := strings.Trim(req.Path, "/")
			if !strings.HasPrefix(path, pathPrefix+"/") {
				path = pathPrefix + "/" + path
			}
			if err := vfs.Write(path, bs); err != nil {
				return Error(err, "save failed")
			}
			rel := strings.TrimPrefix(strings.TrimPrefix(path, pathPrefix), "/")
			webPath := "/" + rel
			out := Text(
				fmt.Sprintf("saved to %s", webPath),
				fmt.Sprintf("Generated %s at %s", req.Preset, webPath),
				fmt.Sprintf("prompt: %s\npreset: %s\nmodel:  %s\n%.1fmb\nlyrics: %s",
					req.Prompt, req.Preset, p.Model, float64(len(bs))/1e6, req.Lyrics),
			)
			tag := "img"
			if p.Ext == "mp3" || strings.HasPrefix(p.Model, "speech") || strings.HasPrefix(p.Model, "music") {
				tag = "audio"
			}
			out.HTML = template.HTML(fmt.Sprintf(`<%s src=%q controls alt=%q></%s>`,
				tag, htmlPrefix+rel, req.Prompt, tag))
			return out
		})
}

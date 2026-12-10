package agentdriver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestStreamModel 验证 OpenAI 兼容 SSE 流在显式 null 错误帧、真实错误帧、断流与重定向阻断下的行为。
func TestStreamModel(t *testing.T) {
	t.Run("explicit_error_null_succeeds", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") != "Bearer sk-test" {
					t.Fatalf("unexpected auth header: %s", r.Header.Get("Authorization"))
				}
				sse := strings.Join([]string{
					`data: {"id":"1","error":null,"choices":[{"delta":{"content":"你好"}}]}`,
					`data: {"id":"1","error": null ,"choices":[{"delta":{"content":"，世界"}}]}`,
					`data: [DONE]`,
					"",
				}, "\n")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			}),
		}
		var chunks []string
		err := StreamModel(context.Background(), client, "https://llm.example.com/v1", "sk-test", ModelRequest{
			Model:    "deepseek-chat",
			Messages: []ModelMessage{{Role: "user", Content: "hi"}},
		}, func(delta string) error {
			chunks = append(chunks, delta)
			return nil
		})
		if err != nil {
			t.Fatalf("StreamModel returned unexpected error: %v", err)
		}
		if got := strings.Join(chunks, ""); got != "你好，世界" {
			t.Fatalf("unexpected answer: %q", got)
		}
	})

	t.Run("real_error_object_fails", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				sse := "data: {\"error\":{\"message\":\"rate limit\"}}\n\ndata: [DONE]\n"
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			}),
		}
		err := StreamModel(context.Background(), client, "https://llm.example.com/v1", "sk-test", ModelRequest{
			Model:    "gpt-4o",
			Messages: []ModelMessage{{Role: "user", Content: "hi"}},
		}, nil)
		if !errors.Is(err, ErrUpstream) {
			t.Fatalf("expected ErrUpstream, got %v", err)
		}
	})

	t.Run("missing_done_marker_fails", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				sse := "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n"
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			}),
		}
		err := StreamModel(context.Background(), client, "https://llm.example.com/v1", "sk-test", ModelRequest{
			Model:    "gpt-4o",
			Messages: []ModelMessage{{Role: "user", Content: "hi"}},
		}, func(string) error { return nil })
		if !errors.Is(err, ErrUpstream) {
			t.Fatalf("expected ErrUpstream on premature EOF, got %v", err)
		}
	})

	t.Run("redirect_blocked", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				h := make(http.Header)
				h.Set("Location", "https://evil.example.com/chat/completions")
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     h,
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			}),
		}
		err := StreamModel(context.Background(), client, "https://llm.example.com/v1", "sk-test", ModelRequest{
			Model:    "gpt-4o",
			Messages: []ModelMessage{{Role: "user", Content: "hi"}},
		}, nil)
		if !errors.Is(err, ErrUpstream) {
			t.Fatalf("expected ErrUpstream on 302 redirect, got %v", err)
		}
	})

	t.Run("multimodal_image_parts_stream", func(t *testing.T) {
		var capturedBody string
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(r.Body)
				capturedBody = string(raw)
				sse := "data: {\"choices\":[{\"delta\":{\"content\":\"图中是架构图\"}}]}\n\ndata: [DONE]\n\n"
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			}),
		}
		var out strings.Builder
		_, err := StreamModelWithUsage(context.Background(), client, "https://llm.example.com/v1", "sk-test", ModelRequest{
			Model: "gpt-4o",
			Messages: []ModelMessage{
				{Role: "system", Content: "你是视觉助手"},
				{
					Role: "user",
					Parts: []ModelContentPart{
						{Type: "text", Text: "请分析图片"},
						{Type: "image_url", ImageURL: &ModelImageURL{URL: "data:image/png;base64,iVBORw0KGgo="}},
					},
				},
			},
		}, func(s string) error {
			out.WriteString(s)
			return nil
		})
		if err != nil {
			t.Fatalf("multimodal stream failed: %v", err)
		}
		if out.String() != "图中是架构图" {
			t.Fatalf("unexpected output: %q", out.String())
		}
		if !strings.Contains(capturedBody, `"content":"你是视觉助手"`) || !strings.Contains(capturedBody, `"image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}`) {
			t.Fatalf("unexpected marshaled multimodal payload: %s", capturedBody)
		}
	})
}

// TestHuaweiCatalogTokenValidation 验证华为目录发现拒绝带换行或首尾空白的非法 Token。
func TestHuaweiCatalogTokenValidation(t *testing.T) {
	called := false
	driver := NewHTTPDriver(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			called = true
			if r.Header.Get("X-Auth-Token") != "valid-token" {
				t.Fatalf("unexpected token: %q", r.Header.Get("X-Auth-Token"))
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"total":1,"items":[{"id":"rt-1","name":"runtime_alpha"}]}`)),
			}, nil
		}),
	})

	for _, badKey := range []string{
		`{"endpoint":"https://agentarts.example.com","token":"bad\r\nInjected: 1"}`,
		`{"endpoint":"https://agentarts.example.com","token":" padded "}`,
		`{"endpoint":"https://agentarts.example.com","token":""}`,
		`{"endpoint":"http://agentarts.example.com","token":"valid-token"}`,
	} {
		_, err := driver.Discover(context.Background(), CatalogQuery{
			Provider:     "huawei_agentarts",
			DiscoveryKey: badKey,
			Application:  "runtime_alpha",
			Page:         1,
			Size:         10,
		})
		if !errors.Is(err, ErrConfiguration) {
			t.Fatalf("expected ErrConfiguration for %s, got %v", badKey, err)
		}
	}
	if called {
		t.Fatal("invalid discovery key must not trigger outbound HTTP call")
	}

	page, err := driver.Discover(context.Background(), CatalogQuery{
		Provider:     "huawei_agentarts",
		DiscoveryKey: `{"endpoint":"https://agentarts.example.com","token":"valid-token"}`,
		Application:  "runtime_alpha",
		Page:         1,
		Size:         10,
	})
	if err != nil || page.Source != "remote" || len(page.Applications) != 1 || !page.Applications[0].Bindable {
		t.Fatalf("unexpected valid catalog result: %+v, err=%v", page, err)
	}
}

// TestHTTPDriverAdapters 验证 HiAgent、Dify 与不支持远端取消协议的会话创建、流式对话及取消语义。
func TestHTTPDriverAdapters(t *testing.T) {
	t.Run("hiagent_create_chat_cancel", func(t *testing.T) {
		driver := NewHTTPDriver(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Apikey") != "hi-key" {
					t.Fatalf("unexpected Apikey header: %q", r.Header.Get("Apikey"))
				}
				switch {
				case strings.HasSuffix(r.URL.Path, "/create_conversation"):
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(`{"Conversation":{"AppConversationID":"conv-1"}}`)),
					}, nil
				case strings.HasSuffix(r.URL.Path, "/chat_query_v2"):
					sse := strings.Join([]string{
						`data: {"event":"message_start","task_id":"task-1","id":"msg-1"}`,
						"",
						`data: {"event":"message","task_id":"task-1","id":"msg-1","answer":"正常回复"}`,
						"",
						`data: {"event":"message_end","task_id":"task-1","id":"msg-1"}`,
						"",
					}, "\n")
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(sse)),
					}, nil
				case strings.HasSuffix(r.URL.Path, "/stop_message"):
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(`{}`)),
					}, nil
				default:
					t.Fatalf("unexpected path: %s", r.URL.Path)
					return nil, nil
				}
			}),
		})
		conn := &Connection{
			Provider:        "hiagent",
			BaseURL:         "https://hiagent.example.com/api/proxy/api/v1",
			AuthType:        "hiagent_app_key",
			CredentialsJSON: `{"appKey":"hi-key"}`,
		}
		target := &Target{Protocol: "hiagent_app_api", RemoteID: "app-1"}
		convID, err := driver.CreateConversation(context.Background(), conn, target, "u-1", map[string]any{"k": "v"})
		if err != nil || convID != "conv-1" {
			t.Fatalf("CreateConversation failed: convID=%q err=%v", convID, err)
		}
		res, err := driver.Chat(context.Background(), &ChatRequest{
			Connection:     conn,
			Target:         target,
			UserID:         "u-1",
			ConversationID: convID,
			Prompt:         "hello",
		}, nil)
		if err != nil || res.Text != "正常回复" || res.RunID != "task-1" || res.MessageID != "msg-1" {
			t.Fatalf("Chat failed: res=%+v err=%v", res, err)
		}
		if err := driver.Cancel(context.Background(), &CancelRequest{
			Connection:     conn,
			Target:         target,
			UserID:         "u-1",
			ConversationID: convID,
			RunID:          res.RunID,
			MessageID:      res.MessageID,
		}); err != nil {
			t.Fatalf("Cancel failed: %v", err)
		}
	})

	t.Run("dify_validate_chat_replace_cancel", func(t *testing.T) {
		driver := NewHTTPDriver(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") != "Bearer dify-key" {
					t.Fatalf("unexpected Authorization: %q", r.Header.Get("Authorization"))
				}
				switch {
				case strings.HasSuffix(r.URL.Path, "/info"):
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(`{"mode":"chat"}`)),
					}, nil
				case strings.HasSuffix(r.URL.Path, "/chat-messages"):
					sse := strings.Join([]string{
						`data: {"event":"message","conversation_id":"dconv-1","task_id":"dtask-1","message_id":"dmsg-1","answer":"初稿"}`,
						"",
						`data: {"event":"message_replace","conversation_id":"dconv-1","task_id":"dtask-1","message_id":"dmsg-1","answer":"替换稿"}`,
						"",
						`data: {"event":"message_end","conversation_id":"dconv-1","task_id":"dtask-1","message_id":"dmsg-1"}`,
						"",
					}, "\n")
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(sse)),
					}, nil
				case strings.HasSuffix(r.URL.Path, "/chat-messages/dtask-1/stop"):
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(`{"result":"success"}`)),
					}, nil
				default:
					t.Fatalf("unexpected path: %s", r.URL.Path)
					return nil, nil
				}
			}),
		})
		conn := &Connection{
			Provider:        "dify",
			BaseURL:         "https://dify.example.com/v1",
			AuthType:        "dify_app_key",
			CredentialsJSON: `{"apiKey":"dify-key"}`,
			Config:          map[string]any{"mode": "chat"},
		}
		target := &Target{Protocol: "dify_chat_api"}
		convID, err := driver.CreateConversation(context.Background(), conn, target, "u-1", nil)
		if err != nil || convID != "" {
			t.Fatalf("prepareDify failed: convID=%q err=%v", convID, err)
		}
		res, err := driver.Chat(context.Background(), &ChatRequest{
			Connection: conn,
			Target:     target,
			UserID:     "u-1",
			Prompt:     "hello",
		}, nil)
		if err != nil || res.Text != "替换稿" || res.ConversationID != "dconv-1" {
			t.Fatalf("dify Chat failed: res=%+v err=%v", res, err)
		}
		if err := driver.Cancel(context.Background(), &CancelRequest{
			Connection: conn,
			Target:     target,
			UserID:     "u-1",
			RunID:      res.RunID,
		}); err != nil {
			t.Fatalf("dify Cancel failed: %v", err)
		}
	})

	t.Run("cancel_unsupported_for_tencent_and_huawei", func(t *testing.T) {
		driver := NewHTTPDriver(&http.Client{})
		err := driver.Cancel(context.Background(), &CancelRequest{
			Connection: &Connection{
				Provider:        "tencent_adp",
				BaseURL:         "https://wss.lke.cloud.tencent.com/v1/qbot/chat/sse",
				AuthType:        "tencent_adp_app_key",
				CredentialsJSON: `{"apiKey":"adp-key"}`,
			},
			Target: &Target{Protocol: "tencent_adp_chat_api"},
			UserID: "u-1",
			RunID:  "run-1",
		})
		if !errors.Is(err, ErrCancelUnsupported) {
			t.Fatalf("expected ErrCancelUnsupported, got %v", err)
		}
	})
}

// TestUsageExtractionAndCompleteModel 验证流式/非流式模型及四大外部供应商驱动的 Token 用量提取与降级语义。
func TestUsageExtractionAndCompleteModel(t *testing.T) {
	t.Run("stream_model_usage_and_400_fallback", func(t *testing.T) {
		calls := 0
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				rawBody, _ := io.ReadAll(r.Body)
				if calls == 1 {
					if !strings.Contains(string(rawBody), `"include_usage":true`) {
						t.Fatalf("expected stream_options on first call: %s", rawBody)
					}
					return &http.Response{
						StatusCode: http.StatusBadRequest,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(`{"error":"unknown stream_options"}`)),
					}, nil
				}
				if strings.Contains(string(rawBody), `"stream_options"`) {
					t.Fatalf("fallback request must omit stream_options: %s", rawBody)
				}
				sse := strings.Join([]string{
					`data: {"choices":[{"delta":{"content":"ok"}}]}`,
					`data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":8,"total_tokens":20}}`,
					`data: [DONE]`,
					"",
				}, "\n")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			}),
		}
		var out strings.Builder
		usage, err := StreamModelWithUsage(context.Background(), client, "https://llm.example.com/v1", "sk-1", ModelRequest{
			Model:    "gpt-4o",
			Messages: []ModelMessage{{Role: "user", Content: "hi"}},
		}, func(s string) error {
			out.WriteString(s)
			return nil
		})
		if err != nil || out.String() != "ok" || calls != 2 {
			t.Fatalf("unexpected stream fallback result: text=%q calls=%d err=%v", out.String(), calls, err)
		}
		if !usage.Known || usage.InputTokens != 12 || usage.OutputTokens != 8 || usage.TotalTokens != 20 {
			t.Fatalf("unexpected usage: %+v", usage)
		}
	})

	t.Run("complete_model_success_and_length_truncation_rejected", func(t *testing.T) {
		finishReason := "stop"
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rawBody, _ := io.ReadAll(r.Body)
				if strings.Contains(string(rawBody), `"stream":true`) || strings.Contains(string(rawBody), `"stream_options"`) {
					t.Fatalf("CompleteModel must disable streaming: %s", rawBody)
				}
				body := `{"choices":[{"finish_reason":"` + finishReason + `","message":{"content":"{\"title\":\"Hello\"}"}}],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45}}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}),
		}
		text, usage, err := CompleteModel(context.Background(), client, "https://llm.example.com/v1", "sk-1", ModelRequest{
			Model:    "gpt-4o",
			Messages: []ModelMessage{{Role: "user", Content: "{}"}},
		})
		if err != nil || text != `{"title":"Hello"}` || !usage.Known || usage.TotalTokens != 45 {
			t.Fatalf("CompleteModel failed: text=%q usage=%+v err=%v", text, usage, err)
		}
		finishReason = "length"
		_, truncatedUsage, err := CompleteModel(context.Background(), client, "https://llm.example.com/v1", "sk-1", ModelRequest{
			Model:    "gpt-4o",
			Messages: []ModelMessage{{Role: "user", Content: "{}"}},
		})
		if !errors.Is(err, ErrUpstream) || !truncatedUsage.Known || truncatedUsage.TotalTokens != 45 {
			t.Fatalf("expected ErrUpstream on truncated completion, got err=%v usage=%+v", err, truncatedUsage)
		}
	})

	t.Run("vendor_drivers_usage_known_and_unknown", func(t *testing.T) {
		driver := NewHTTPDriver(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var sse string
				switch {
				case strings.HasSuffix(r.URL.Path, "/chat-messages"):
					sse = strings.Join([]string{
						`data: {"event":"message","conversation_id":"dc","task_id":"dt","message_id":"dm","answer":"dify-ok"}`,
						"",
						`data: {"event":"message_end","conversation_id":"dc","task_id":"dt","message_id":"dm","metadata":{"usage":{"prompt_tokens":11,"completion_tokens":22,"total_tokens":33}}}`,
						"",
					}, "\n")
				case strings.HasSuffix(r.URL.Path, "/chat_query_v2"):
					sse = strings.Join([]string{
						`data: {"event":"message","task_id":"ht","id":"hm","answer":"hi-ok"}`,
						"",
						`data: {"event":"message_end","task_id":"ht","id":"hm","usage":{"input_tokens":5,"output_tokens":7}}`,
						"",
					}, "\n")
				case strings.HasSuffix(r.URL.Path, "/chat"):
					sse = `data: {"Type":"response.completed","Response":{"Role":"assistant","RecordId":"rec-1","ConversationId":"12345678901234567890123456789012","Status":"success","Usage":{"InputTokens":100,"OutputTokens":50,"TotalTokens":150},"Messages":[{"Type":"reply","MessageId":"m-1","Status":"success","Contents":[{"Type":"text","Text":"adp-ok"}]}]}}` + "\n\n"
				case strings.Contains(r.URL.Path, "/runtimes/rt-1/invocations"):
					sse = strings.Join([]string{
						`data: {"event":"start","executionId":"exec-1"}`,
						"",
						`data: {"event":"summary_response","role":"assistant","content":"\"hw-ok\""}`,
						"",
						`data: {"event":"end","usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`,
						"",
					}, "\n")
				default:
					t.Fatalf("unexpected path: %s", r.URL.Path)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			}),
		})

		difyRes, err := driver.Chat(context.Background(), &ChatRequest{
			Connection: &Connection{Provider: "dify", BaseURL: "https://dify.example.com/v1", AuthType: "dify_app_key", CredentialsJSON: `{"apiKey":"k"}`, Config: map[string]any{"mode": "chat"}},
			Target:     &Target{Protocol: "dify_chat_api"},
			UserID:     "u",
			Prompt:     "hi",
		}, nil)
		if err != nil || !difyRes.Usage.Known || difyRes.Usage.TotalTokens != 33 {
			t.Fatalf("dify usage mismatch: %+v err=%v", difyRes, err)
		}

		hiRes, err := driver.Chat(context.Background(), &ChatRequest{
			Connection:     &Connection{Provider: "hiagent", BaseURL: "https://hi.example.com/v1", AuthType: "hiagent_app_key", CredentialsJSON: `{"appKey":"k"}`},
			Target:         &Target{Protocol: "hiagent_app_api", RemoteID: "app"},
			UserID:         "u",
			ConversationID: "c1",
			Prompt:         "hi",
		}, nil)
		if err != nil || !hiRes.Usage.Known || hiRes.Usage.InputTokens != 5 || hiRes.Usage.OutputTokens != 7 || hiRes.Usage.TotalTokens != 12 {
			t.Fatalf("hiagent usage mismatch: %+v err=%v", hiRes, err)
		}

		adpRes, err := driver.Chat(context.Background(), &ChatRequest{
			Connection:     &Connection{Provider: "tencent_adp", BaseURL: "https://adp.example.com", AuthType: "tencent_adp_app_key", CredentialsJSON: `{"apiKey":"k"}`},
			Target:         &Target{Protocol: "tencent_adp_chat_api"},
			UserID:         "u",
			ConversationID: "12345678901234567890123456789012",
			Prompt:         "hi",
		}, nil)
		if err != nil || !adpRes.Usage.Known || adpRes.Usage.TotalTokens != 150 {
			t.Fatalf("adp usage mismatch: %+v err=%v", adpRes, err)
		}

		hwRes, err := driver.Chat(context.Background(), &ChatRequest{
			Connection:     &Connection{Provider: "huawei_agentarts", BaseURL: "https://hw.example.com", AuthType: "huawei_agentarts_app_key", CredentialsJSON: `{"apiKey":"k"}`, Config: map[string]any{"runtimeName": "rt-1"}},
			Target:         &Target{Protocol: "huawei_agentarts_app_api", RemoteID: "rt-1"},
			UserID:         "u",
			ConversationID: "conv-hw-1",
			Prompt:         "hi",
		}, nil)
		if err != nil || !hwRes.Usage.Known || hwRes.Usage.TotalTokens != 13 {
			t.Fatalf("huawei usage mismatch: %+v err=%v", hwRes, err)
		}
	})
}

// TestModelMessageMultimodalCodecAndLimits 验证多模态消息 JSON 编解码兼容纯文本与视觉数组，且按是否包含图片动态切换请求体上限。
func TestModelMessageMultimodalCodecAndLimits(t *testing.T) {
	plain := ModelMessage{Role: "user", Content: "你好"}
	plainRaw, err := json.Marshal(plain)
	if err != nil {
		t.Fatalf("marshal plain failed: %v", err)
	}
	if string(plainRaw) != `{"role":"user","content":"你好"}` {
		t.Fatalf("unexpected plain json: %s", plainRaw)
	}
	var decodedPlain ModelMessage
	if err := json.Unmarshal(plainRaw, &decodedPlain); err != nil {
		t.Fatalf("unmarshal plain failed: %v", err)
	}
	if decodedPlain.Role != "user" || decodedPlain.Content != "你好" || len(decodedPlain.Parts) != 0 {
		t.Fatalf("unexpected decoded plain: %+v", decodedPlain)
	}

	multi := ModelMessage{
		Role: "user",
		Parts: []ModelContentPart{
			{Type: "text", Text: "第一段\n"},
			{Type: "text", Text: "第二段"},
			{Type: "image_url", ImageURL: &ModelImageURL{URL: "data:image/webp;base64,UklGRg=="}},
		},
	}
	multiRaw, err := json.Marshal(multi)
	if err != nil {
		t.Fatalf("marshal multimodal failed: %v", err)
	}
	var decodedMulti ModelMessage
	if err := json.Unmarshal(multiRaw, &decodedMulti); err != nil {
		t.Fatalf("unmarshal multimodal failed: %v", err)
	}
	if decodedMulti.Content != "第一段\n第二段" || len(decodedMulti.Parts) != 3 || decodedMulti.Parts[2].ImageURL == nil || decodedMulti.Parts[2].ImageURL.URL != "data:image/webp;base64,UklGRg==" {
		t.Fatalf("unexpected decoded multimodal: %+v", decodedMulti)
	}

	plainReq := ModelRequest{Model: "gpt-4o", Messages: []ModelMessage{plain}}
	multiReq := ModelRequest{Model: "gpt-4o", Messages: []ModelMessage{multi}}
	if plainReq.maxInputBodyBytes() != externalAgentInputLimit {
		t.Fatalf("expected plain input limit %d, got %d", externalAgentInputLimit, plainReq.maxInputBodyBytes())
	}
	if multiReq.maxInputBodyBytes() != modelMultimodalInputLimit {
		t.Fatalf("expected multimodal input limit %d, got %d", modelMultimodalInputLimit, multiReq.maxInputBodyBytes())
	}

	// CompleteModel 发送多模态消息并解析 usage
	var captured string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(r.Body)
			captured = string(b)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"choices":[{"finish_reason":"stop","message":{"content":"识别成功"}}],"usage":{"prompt_tokens":20,"completion_tokens":4,"total_tokens":24}}`)),
			}, nil
		}),
	}
	answer, usage, err := CompleteModel(context.Background(), client, "https://llm.example.com/v1", "sk-test", multiReq)
	if err != nil || answer != "识别成功" || !usage.Known || usage.TotalTokens != 24 {
		t.Fatalf("CompleteModel multimodal failed: answer=%q usage=%+v err=%v", answer, usage, err)
	}
	if !strings.Contains(captured, `"type":"image_url"`) {
		t.Fatalf("expected multimodal array in CompleteModel request body: %s", captured)
	}
}

// TestModelToolCallingStreamAssemblyRoundTripAndUsage 验证多帧交错 delta.tool_calls 按 index 重组、role=tool 往返编码、非流式 tool_calls 与累计 Usage 聚合。
func TestModelToolCallingStreamAssemblyRoundTripAndUsage(t *testing.T) {
	tool := ModelTool{
		Name:        "retrieve_knowledge",
		Description: "查询授权知识库",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`),
	}
	rawTool, err := json.Marshal(tool)
	if err != nil || !strings.Contains(string(rawTool), `"type":"function"`) || !strings.Contains(string(rawTool), `"name":"retrieve_knowledge"`) {
		t.Fatalf("unexpected marshaled ModelTool: %s err=%v", rawTool, err)
	}
	var decodedTool ModelTool
	if err := json.Unmarshal(rawTool, &decodedTool); err != nil || decodedTool.Name != "retrieve_knowledge" {
		t.Fatalf("unmarshal ModelTool failed: %+v err=%v", decodedTool, err)
	}

	emptySchemaTool, err := json.Marshal(ModelTool{Name: "ping"})
	if err != nil || !strings.Contains(string(emptySchemaTool), `"parameters":{"type":"object","properties":{}}`) {
		t.Fatalf("expected default empty object schema, got %s err=%v", emptySchemaTool, err)
	}

	var round int
	var secondRequestBody string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(r.Body)
			round++
			if round == 1 {
				if !strings.Contains(string(b), `"tools":[{"type":"function"`) {
					t.Fatalf("expected tools in first turn request: %s", b)
				}
				sse := strings.Join([]string{
					`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_ont","type":"function","function":{"name":"ontology_action_1","arguments":"{\"id\":"}}]}}]}`,
					"",
					`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_rag","type":"function","function":{"name":"retrieve_","arguments":"{\"que"}}]}}]}`,
					"",
					`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"knowledge","arguments":"ry\":\"教案\"}"}},{"index":1,"function":{"arguments":"\"b1\"}"}}]}}]}`,
					"",
					`data: {"choices":[{"finish_reason":"tool_calls","delta":{}}],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45}}`,
					"",
					`data: [DONE]`,
					"",
				}, "\n")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			}
			secondRequestBody = string(b)
			sse := strings.Join([]string{
				`data: {"choices":[{"delta":{"content":"综合查询"}}]}`,
				"",
				`data: {"choices":[{"finish_reason":"stop","delta":{"content":"完成"}}],"usage":{"prompt_tokens":55,"completion_tokens":8,"total_tokens":63}}`,
				"",
				`data: [DONE]`,
				"",
			}, "\n")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(sse)),
			}, nil
		}),
	}

	messages := []ModelMessage{
		{Role: "system", Content: "你是教学助手"},
		{Role: "user", Content: "查询教案与备课本"},
	}
	var callbackCalls []ModelToolCall
	u1, err := StreamModelWithUsage(context.Background(), client, "https://llm.example.com/v1", "sk-tool", ModelRequest{
		Model:    "gpt-4o",
		Messages: messages,
		Tools:    []ModelTool{tool},
		OnToolCalls: func(calls []ModelToolCall) {
			callbackCalls = calls
		},
	}, nil)
	if err != nil {
		t.Fatalf("first turn StreamModelWithUsage failed: %v", err)
	}
	if len(callbackCalls) != 2 ||
		callbackCalls[0].ID != "call_rag" || callbackCalls[0].Name != "retrieve_knowledge" || callbackCalls[0].Arguments != `{"query":"教案"}` ||
		callbackCalls[1].ID != "call_ont" || callbackCalls[1].Name != "ontology_action_1" || callbackCalls[1].Arguments != `{"id":"b1"}` {
		t.Fatalf("unexpected assembled tool_calls: %+v", callbackCalls)
	}

	assistantMsg := ModelMessage{Role: "assistant", ToolCalls: callbackCalls}
	assistantRaw, err := json.Marshal(assistantMsg)
	if err != nil {
		t.Fatalf("marshal assistant tool_calls failed: %v", err)
	}
	var decodedAssistant ModelMessage
	if err := json.Unmarshal(assistantRaw, &decodedAssistant); err != nil || len(decodedAssistant.ToolCalls) != 2 || decodedAssistant.ToolCalls[0].Name != "retrieve_knowledge" {
		t.Fatalf("round-trip assistant tool_calls failed: %+v err=%v", decodedAssistant, err)
	}

	toolMsg1 := ModelMessage{Role: "tool", ToolCallID: "call_rag", Content: `{"chunks":["教案A"]}`}
	toolMsg2 := ModelMessage{Role: "tool", ToolCallID: "call_ont", Content: `{"data":[{"id":"b1","title":"备课本1"}]}`}
	var decodedToolMsg ModelMessage
	rawToolMsg, _ := json.Marshal(toolMsg1)
	if err := json.Unmarshal(rawToolMsg, &decodedToolMsg); err != nil || decodedToolMsg.Role != "tool" || decodedToolMsg.ToolCallID != "call_rag" {
		t.Fatalf("round-trip tool message failed: %+v err=%v", decodedToolMsg, err)
	}

	messages = append(messages, assistantMsg, toolMsg1, toolMsg2)
	var streamed strings.Builder
	turn2, err := StreamModelTurn(context.Background(), client, "https://llm.example.com/v1", "sk-tool", ModelRequest{
		Model:    "gpt-4o",
		Messages: messages,
		Tools:    []ModelTool{tool},
	}, func(s string) error {
		streamed.WriteString(s)
		return nil
	})
	if err != nil || turn2.Content != "综合查询完成" || streamed.String() != "综合查询完成" {
		t.Fatalf("second turn StreamModelTurn failed: res=%+v err=%v", turn2, err)
	}
	if !strings.Contains(secondRequestBody, `"tool_call_id":"call_rag"`) || !strings.Contains(secondRequestBody, `"tool_calls":[`) {
		t.Fatalf("expected assistant tool_calls and tool_call_id in second request body: %s", secondRequestBody)
	}

	totalUsage := u1.Add(turn2.Usage)
	if !totalUsage.Known || totalUsage.InputTokens != 85 || totalUsage.OutputTokens != 23 || totalUsage.TotalTokens != 108 {
		t.Fatalf("unexpected cumulative Usage: %+v", totalUsage)
	}

	// 验证非流式 CompleteModelTurn 解析 tool_calls 以及非法越界 index 拦截
	nonStreamClient := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"choices":[{"finish_reason":"tool_calls","message":{"content":null,"tool_calls":[{"id":"c9","type":"function","function":{"name":"render_a2ui","arguments":"{\"surfaceId\":\"card\"}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)),
			}, nil
		}),
	}
	nonStreamRes, err := CompleteModelTurn(context.Background(), nonStreamClient, "https://llm.example.com/v1", "sk-tool", ModelRequest{
		Model:    "gpt-4o",
		Messages: []ModelMessage{{Role: "user", Content: "展示卡片"}},
	})
	if err != nil || len(nonStreamRes.ToolCalls) != 1 || nonStreamRes.ToolCalls[0].Name != "render_a2ui" || nonStreamRes.Usage.TotalTokens != 15 {
		t.Fatalf("CompleteModelTurn tool_calls failed: %+v err=%v", nonStreamRes, err)
	}

	badIndexClient := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":99,\"function\":{\"name\":\"x\"}}]}}]}\n\ndata: [DONE]\n\n")),
			}, nil
		}),
	}
	if _, err := StreamModelTurn(context.Background(), badIndexClient, "https://llm.example.com/v1", "sk-tool", ModelRequest{
		Model:    "gpt-4o",
		Messages: []ModelMessage{{Role: "user", Content: "bad"}},
	}, nil); err != ErrUpstream {
		t.Fatalf("expected ErrUpstream for out-of-range tool_call index, got %v", err)
	}
}

// 职责: 客户端请求 response_format=b64_json 而上游图像接口只返回 url 时，下载图片并补齐 data[].b64_json。
// 关联文件:
//   internal/server/orchestrator/orchestrator.go
//   internal/server/orchestrator/pass_through.go
//   llm/transformer/shared/image_fetch.go
//   llm/transformer/openai/image_outbound.go
// 注意事项:
//   在原始响应层改写，必须在 captureRawProviderResponse 之前执行（注册在其之后），透传响应才能拿到补齐后的 body。
//   只处理 OpenAI Images 格式（data 为数组）；下载失败时保留原响应，不让整个请求失败。
//   是否需要 b64 以实际发往上游的 JSON body 为准（覆写、透传都会改它），multipart 才回退到解析后的请求。

package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"golang.org/x/sync/errgroup"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

const (
	imageB64FillMaxImages   = 16
	imageB64FillConcurrency = 4
	imageB64FillBudget      = 2 * time.Minute
)

// fillImageB64JSON downloads URL-only image results when the client asked for b64_json.
func fillImageB64JSON(outbound *PersistentOutboundTransformer) pipeline.Middleware {
	return pipeline.OnRawResponse("fill-image-b64-json", func(ctx context.Context, response *httpclient.Response) (*httpclient.Response, error) {
		if !wantsImageB64JSON(outbound.state, response) {
			return response, nil
		}

		body, filled := fillMissingImageB64(ctx, imageFetchOptions(outbound), response.Body)
		if filled == 0 {
			return response, nil
		}

		// The persisted execution body is the filled one; this marks that it was rewritten.
		log.Info(ctx, "filled image b64_json from upstream urls", log.Int("images", filled))

		cloned := *response
		cloned.Body = body

		return &cloned, nil
	})
}

func wantsImageB64JSON(state *PersistenceState, response *httpclient.Response) bool {
	if state == nil || response == nil || len(response.Body) == 0 {
		return false
	}

	rawReq := state.RawProviderRequest
	if rawReq == nil {
		return false
	}

	switch llm.APIFormat(rawReq.APIFormat) {
	case llm.APIFormatOpenAIImageGeneration, llm.APIFormatOpenAIImageEdit, llm.APIFormatOpenAIImageVariation:
	default:
		return false
	}

	if !gjson.GetBytes(response.Body, "data").IsArray() {
		return false
	}

	return strings.EqualFold(requestedImageResponseFormat(state.LlmRequest, rawReq), "b64_json")
}

// requestedImageResponseFormat prefers the body actually sent upstream, which
// already reflects channel overrides and pass-through replay.
func requestedImageResponseFormat(llmReq *llm.Request, rawReq *httpclient.Request) string {
	if gjson.ValidBytes(rawReq.Body) {
		return gjson.GetBytes(rawReq.Body, "response_format").String()
	}

	if llmReq == nil || llmReq.Image == nil {
		return ""
	}

	return llmReq.Image.ResponseFormat
}

// imageFetchOptions mirrors CustomizeExecutor's proxy choice so downloads take the same route as the request.
func imageFetchOptions(outbound *PersistentOutboundTransformer) shared.ImageFetchOptions {
	var client *httpclient.HttpClient

	channel := outbound.GetCurrentChannel()

	switch {
	case outbound.state.Proxy != nil && channel != nil && channel.HTTPClient != nil:
		client = channel.HTTPClient.WithProxy(outbound.state.Proxy)
	case outbound.state.Proxy != nil:
		client = httpclient.NewHttpClientWithProxy(outbound.state.Proxy)
	case channel != nil && channel.HTTPClient != nil:
		client = channel.HTTPClient
	}

	opts := shared.ImageFetchOptions{}
	if client != nil {
		opts.Client = client.GetNativeClient()
	}

	// The channel's own host is operator-configured, so a private relay may serve images from it.
	if rawReq := outbound.state.RawProviderRequest; rawReq != nil {
		opts.TrustedHosts = []string{shared.HostOf(rawReq.URL)}
	}

	return opts
}

// fillMissingImageB64 downloads url-only items concurrently and writes them back in one pass.
func fillMissingImageB64(ctx context.Context, opts shared.ImageFetchOptions, body []byte) ([]byte, int) {
	items := gjson.GetBytes(body, "data").Array()
	if len(items) > imageB64FillMaxImages {
		log.Warn(ctx, "skipping image b64_json fill: too many images", log.Int("images", len(items)))
		return body, 0
	}

	results := make([]string, len(items))

	var group errgroup.Group

	group.SetLimit(imageB64FillConcurrency)

	fetchCtx, cancel := context.WithTimeout(ctx, imageB64FillBudget)
	defer cancel()

	for i, item := range items {
		imageURL := item.Get("url").String()
		if item.Get("b64_json").String() != "" || imageURL == "" {
			continue
		}

		group.Go(func() error {
			image, err := shared.FetchImageBase64(fetchCtx, imageURL, opts)
			if err != nil {
				log.Warn(ctx, "failed to convert image url to b64_json", log.Int("index", i), log.Cause(err))
				return nil
			}

			// Each goroutine owns a distinct index, so no lock is needed.
			results[i] = image.Base64

			return nil
		})
	}

	_ = group.Wait()

	filled := 0

	for i, b64 := range results {
		if b64 == "" {
			continue
		}

		updated, err := sjson.SetBytes(body, fmt.Sprintf("data.%d.b64_json", i), b64)
		if err != nil {
			log.Warn(ctx, "failed to set image b64_json", log.Int("index", i), log.Cause(err))
			continue
		}

		body = updated
		filled++
	}

	return body, filled
}

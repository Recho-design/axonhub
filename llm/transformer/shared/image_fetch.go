// 职责: 把上游返回的图片 URL（http(s) 或 data URL）安全地下载并转成 base64，供各图像出站与网关兜底复用。
// 关联文件:
//   internal/server/orchestrator/image_b64_fallback.go
//   llm/transformer/modelscope/image.go
//   llm/transformer/zai/image.go
// 注意事项:
//   URL 来自上游响应，不完全可信：默认拒绝环回、私网、链路本地等地址，重定向的每一跳都会重新校验。
//   非私网模式会在拨号时再次校验地址，防止 DNS rebinding；访问内网对象存储需由调用方显式放开。
//   错误信息只带脱敏后的 scheme://host/path，不能带 query（预签名 URL 的签名在 query 里）。

package shared

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xurl"
)

// DefaultMaxImageDownloadBytes caps a single downloaded image.
const DefaultMaxImageDownloadBytes = 50 * 1024 * 1024

const maxImageDownloadRedirects = 5

// ImageFetchOptions controls how FetchImageBase64 downloads an image.
type ImageFetchOptions struct {
	// Client performs the download; nil uses http.DefaultClient. Its transport
	// (proxy, TLS) is reused, but redirects are always checked by the fetcher.
	Client *http.Client
	// MaxBytes caps the image size; zero or negative uses DefaultMaxImageDownloadBytes.
	MaxBytes int64
	// AllowPrivateNetwork disables the loopback/private/link-local address check.
	AllowPrivateNetwork bool
	// TrustedHosts skip the address check, e.g. the operator-configured channel host.
	TrustedHosts []string
}

// FetchedImage is a downloaded image encoded as standard base64.
type FetchedImage struct {
	Base64    string
	MediaType string
}

// FetchImageBase64 resolves a data URL in place or downloads an http(s) image URL.
// The response must be 200 and its content must be an image.
func FetchImageBase64(ctx context.Context, rawURL string, opts ImageFetchOptions) (*FetchedImage, error) {
	opts.TrustedHosts = nonEmptyTrustedHosts(opts.TrustedHosts)

	if xurl.IsDataURL(rawURL) {
		parsed := xurl.ParseDataURL(rawURL)
		if parsed == nil || !parsed.IsBase64 || parsed.Data == "" {
			return nil, errors.New("invalid image data URL")
		}

		return &FetchedImage{Base64: parsed.Data, MediaType: parsed.MediaType}, nil
	}

	target, err := url.Parse(rawURL)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" {
		return nil, errors.New("unsupported image url")
	}

	if err := checkImageHost(ctx, target, opts); err != nil {
		return nil, err
	}

	body, header, err := downloadImage(ctx, target, opts)
	if err != nil {
		return nil, err
	}

	mediaType, ok := detectImageMediaType(body, header)
	if !ok {
		return nil, fmt.Errorf("content at %s is not an image (%s)", redactURL(target), mediaType)
	}

	return &FetchedImage{Base64: base64.StdEncoding.EncodeToString(body), MediaType: mediaType}, nil
}

func downloadImage(ctx context.Context, target *url.URL, opts ImageFetchOptions) ([]byte, string, error) {
	client, cleanup := imageFetchClient(opts)
	if cleanup != nil {
		defer cleanup()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, "", fmt.Errorf("build image request for %s failed", redactURL(target))
	}

	req.Header.Set("Accept", "image/*")

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("download image %s: %w", redactURL(target), unwrapURLError(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("download image %s: HTTP %d", redactURL(target), resp.StatusCode)
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxImageDownloadBytes
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read image %s: %w", redactURL(target), unwrapURLError(err))
	}

	if int64(len(body)) > maxBytes {
		return nil, "", fmt.Errorf("image %s exceeds %d bytes", redactURL(target), maxBytes)
	}

	if len(body) == 0 {
		return nil, "", fmt.Errorf("image %s is empty", redactURL(target))
	}

	return body, resp.Header.Get("Content-Type"), nil
}

// imageFetchClient copies the caller's client so the redirect policy never leaks into it.
// When private networks are disallowed, it wraps the copied client with SSRF protection
// and returns a cleanup callback for newly cloned transports.
func imageFetchClient(opts ImageFetchOptions) (*http.Client, func()) {
	base := opts.Client
	if base == nil {
		base = http.DefaultClient
	}

	client := *base
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxImageDownloadRedirects {
			return errors.New("too many redirects")
		}

		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return errors.New("redirect to unsupported scheme")
		}

		if len(via) > 0 && via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme == "http" {
			return errors.New("redirect downgrades https to http")
		}

		return checkImageHost(req.Context(), req.URL, opts)
	}

	if opts.AllowPrivateNetwork {
		return &client, nil
	}

	_, isStdTransport := client.Transport.(*http.Transport)
	ownsClonedTransport := client.Transport == nil || isStdTransport
	protected := httpclient.WithSSRFProtection(&client, opts.TrustedHosts...)
	if !ownsClonedTransport {
		return protected, nil
	}

	return protected, protected.CloseIdleConnections
}

func checkImageHost(ctx context.Context, target *url.URL, opts ImageFetchOptions) error {
	host := target.Hostname()
	if opts.AllowPrivateNetwork || isTrustedImageHost(host, opts.TrustedHosts) {
		return nil
	}

	addrs := []netip.Addr{}
	if addr, err := netip.ParseAddr(host); err == nil {
		addrs = append(addrs, addr)
	} else {
		resolved, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return fmt.Errorf("resolve image host %s failed", host)
		}

		addrs = resolved
	}

	for _, addr := range addrs {
		if isBlockedImageAddr(addr) {
			return fmt.Errorf("image host %s resolves to a non-public address", host)
		}
	}

	return nil
}

// HostOf returns the hostname of rawURL, or "" when it cannot be parsed.
func HostOf(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}

	return parsed.Hostname()
}

func isTrustedImageHost(host string, trusted []string) bool {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	for _, candidate := range trusted {
		candidate = strings.TrimSuffix(strings.TrimSpace(candidate), ".")
		if candidate != "" && strings.EqualFold(candidate, host) {
			return true
		}
	}

	return false
}

func nonEmptyTrustedHosts(hosts []string) []string {
	filtered := make([]string, 0, len(hosts))
	for _, host := range hosts {
		if host = strings.TrimSpace(host); host != "" {
			filtered = append(filtered, host)
		}
	}

	return filtered
}

var carrierGradeNAT = netip.MustParsePrefix("100.64.0.0/10")

func isBlockedImageAddr(addr netip.Addr) bool {
	addr = addr.Unmap()

	return !addr.IsValid() ||
		addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		carrierGradeNAT.Contains(addr)
}

// detectImageMediaType trusts byte sniffing first; the header is only used when
// sniffing cannot tell (formats such as AVIF are reported as octet-stream).
func detectImageMediaType(body []byte, header string) (string, bool) {
	sniffed := http.DetectContentType(body)
	if strings.HasPrefix(sniffed, "image/") {
		return sniffed, true
	}

	declared := strings.TrimSpace(strings.Split(header, ";")[0])
	if sniffed == "application/octet-stream" && strings.HasPrefix(strings.ToLower(declared), "image/") {
		return declared, true
	}

	return sniffed, false
}

func unwrapURLError(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr.Err
	}

	return err
}

func redactURL(value *url.URL) string {
	redacted := *value
	redacted.User = nil
	redacted.RawQuery = ""
	redacted.ForceQuery = false
	redacted.Fragment = ""

	return redacted.String()
}

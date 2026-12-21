// Package config turns the environment into one validated struct, once, at
// startup. Nothing else in the service reads an environment variable.
package config

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/basicallysource/asset-service/internal/imaging"
	"github.com/basicallysource/asset-service/internal/renditions"
	"github.com/basicallysource/asset-service/internal/video"
)

// Prefix every variable this service reads.
const prefix = "ASSET_"

// Config is everything the service needs to run.
type Config struct {
	Addr     string
	LogLevel string

	DBPath   string
	SpoolDir string

	MaxUploadBytes int64
	UploadTimeout  time.Duration
	SignedURLTTL   time.Duration

	// PublicBaseURL is where readers fetch public objects -- a CDN or other
	// edge in front of the same bucket.
	PublicBaseURL string
	// PublicNamespaces are the namespaces allowed to hold public objects.
	// Empty means no upload may be public, which is the only safe default.
	PublicNamespaces []string

	// Renditions controls whether derived forms are produced at all, and what
	// they look like when they are.
	Renditions        bool
	RenditionWidths   []int
	RenditionQuality  int
	RenditionPoll     time.Duration
	RenditionAttempts int
	// RenditionMaxPixels and RenditionMaxSide bound the images a worker will
	// decode; anything larger is failed, with the reason, rather than tried.
	RenditionMaxPixels int
	RenditionMaxSide   int

	// Slicing is whether this deployment slices models with OrcaSlicer. Off,
	// a model's ladder is its render alone and its manifest says how to
	// supply the slice reports instead.
	Slicing bool

	// VideoWidths, VideoCRF and VideoPreset describe the encodes made for an
	// uploaded video. The preset is the dial an operator on a shared machine
	// actually wants: it trades encode time against file size.
	VideoWidths []int
	VideoCRF    int
	VideoPreset string

	// GitHubClientID enables sign-in. Empty means this service issues no
	// credentials of its own and an operator mints them on the host. It is a
	// device-flow client id, which is public by design -- there is no secret.
	GitHubClientID string
	// AdminLogins are the GitHub logins that get full rights on sign-in.
	AdminLogins []string
	// ClientIPHeader is the header a proxy in front of this service sets to
	// the real client address. Empty means trust none, which is the only safe
	// default: any caller can send a header.
	ClientIPHeader string
	// IdentityURL is the identity service a browser's grant ticket is checked
	// with, by its origin. Empty means no asset is read with a ticket.
	IdentityURL string

	S3Endpoint  string
	S3Region    string
	S3Bucket    string
	S3AccessKey string
	S3SecretKey string
	S3PathStyle bool
}

// Load reads and validates the environment. It reports every problem at once:
// a deploy that is missing three variables should say so on the first attempt.
func Load() (Config, error) {
	var problems []string

	cfg := Config{
		Addr:          optional("ADDR", ":8080"),
		LogLevel:      optional("LOG_LEVEL", "info"),
		DBPath:        required("DB_PATH", &problems),
		SpoolDir:      optional("SPOOL_DIR", ""),
		PublicBaseURL: strings.TrimRight(required("PUBLIC_BASE_URL", &problems), "/"),
		S3Endpoint:    required("S3_ENDPOINT", &problems),
		S3Region:      required("S3_REGION", &problems),
		S3Bucket:      required("S3_BUCKET", &problems),
		S3AccessKey:   required("S3_ACCESS_KEY", &problems),
		S3SecretKey:   required("S3_SECRET_KEY", &problems),
	}

	cfg.PublicNamespaces = namespaces("PUBLIC_NAMESPACES", &problems)
	cfg.MaxUploadBytes = bytesValue("MAX_UPLOAD_BYTES", 256<<20, &problems)
	cfg.UploadTimeout = duration("UPLOAD_TIMEOUT", 30*time.Minute, &problems)
	cfg.SignedURLTTL = duration("SIGNED_URL_TTL", 15*time.Minute, &problems)
	cfg.S3PathStyle = boolean("S3_PATH_STYLE", false, &problems)
	cfg.GitHubClientID = optional("GITHUB_CLIENT_ID", "")
	cfg.AdminLogins = list("ADMIN_GITHUB_LOGINS")
	cfg.ClientIPHeader = optional("CLIENT_IP_HEADER", "")
	cfg.IdentityURL = strings.TrimRight(optional("IDENTITY_URL", ""), "/")
	cfg.Renditions = boolean("RENDITIONS", true, &problems)
	cfg.RenditionWidths = widths("RENDITION_WIDTHS", imaging.DefaultWidths, &problems)
	cfg.RenditionQuality = number("RENDITION_QUALITY", imaging.DefaultQuality, 1, 100, &problems)
	cfg.RenditionPoll = duration("RENDITION_POLL", renditions.DefaultPoll, &problems)
	cfg.RenditionAttempts = number("RENDITION_ATTEMPTS", renditions.DefaultMaxAttempts, 1, 100, &problems)
	cfg.RenditionMaxPixels = number("RENDITION_MAX_MEGAPIXELS", imaging.DefaultMaxPixels/1e6, 1, 10_000, &problems) * 1e6
	cfg.RenditionMaxSide = number("RENDITION_MAX_SIDE", imaging.DefaultMaxSide, 1, 1_000_000, &problems)
	cfg.Slicing = boolean("SLICING", true, &problems)
	cfg.VideoWidths = widths("VIDEO_WIDTHS", video.DefaultWidths, &problems)
	cfg.VideoCRF = number("VIDEO_CRF", video.DefaultCRF, 0, 51, &problems)
	if preset := lookup("VIDEO_PRESET"); preset != "" {
		cfg.VideoPreset = preset
	} else {
		cfg.VideoPreset = video.DefaultPreset
	}

	if len(problems) > 0 {
		return Config{}, fmt.Errorf("config: %s", strings.Join(problems, "; "))
	}
	return cfg, nil
}

func lookup(name string) string { return strings.TrimSpace(os.Getenv(prefix + name)) }

func optional(name, fallback string) string {
	if v := lookup(name); v != "" {
		return v
	}
	return fallback
}

func required(name string, problems *[]string) string {
	v := lookup(name)
	if v == "" {
		*problems = append(*problems, prefix+name+" is required")
	}
	return v
}

func duration(name string, fallback time.Duration, problems *[]string) time.Duration {
	raw := lookup(name)
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		*problems = append(*problems, prefix+name+" must be a positive duration like 15m")
		return fallback
	}
	return d
}

// bytesValue accepts a plain byte count or a size like 256MiB, because a
// deploy that means a quarter of a gigabyte should not have to count zeroes.
func bytesValue(name string, fallback int64, problems *[]string) int64 {
	raw := lookup(name)
	if raw == "" {
		return fallback
	}

	multiplier := int64(1)
	for suffix, factor := range map[string]int64{
		"KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30,
	} {
		if trimmed, ok := strings.CutSuffix(raw, suffix); ok {
			raw, multiplier = strings.TrimSpace(trimmed), factor
			break
		}
	}

	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		*problems = append(*problems, prefix+name+" must be a positive size like 268435456 or 256MiB")
		return fallback
	}
	return n * multiplier
}

// widths parses a comma-separated list of image widths.
func widths(name string, fallback []int, problems *[]string) []int {
	raw := lookup(name)
	if raw == "" {
		return fallback
	}

	var parsed []int
	for _, field := range strings.Split(raw, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil || n < 1 || n > 20000 {
			*problems = append(*problems, prefix+name+" must be a comma-separated list of pixel widths")
			return fallback
		}
		parsed = append(parsed, n)
	}
	sort.Ints(parsed)
	return parsed
}

// list parses a comma-separated setting into its non-empty parts.
func list(name string) []string {
	var out []string
	for _, field := range strings.Split(lookup(name), ",") {
		if field = strings.TrimSpace(field); field != "" {
			out = append(out, field)
		}
	}
	return out
}

// namespaces parses a comma-separated list of explicit namespace names.
// Wildcards and malformed names are refused at startup rather than silently
// widening or narrowing who may publish.
func namespaces(name string, problems *[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, field := range list(name) {
		if !validNamespaceName(field) {
			*problems = append(*problems, fmt.Sprintf("%s%s contains invalid namespace %q (must be lowercase letters, digits and dashes)", prefix, name, field))
			return nil
		}
		if !seen[field] {
			seen[field] = true
			out = append(out, field)
		}
	}
	return out
}

func validNamespaceName(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if isAlphaNum {
			continue
		}
		if c == '-' && i > 0 && i < len(s)-1 {
			continue
		}
		return false
	}
	return true
}

func number(name string, fallback, low, high int, problems *[]string) int {
	raw := lookup(name)
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < low || n > high {
		*problems = append(*problems, fmt.Sprintf("%s%s must be a number between %d and %d", prefix, name, low, high))
		return fallback
	}
	return n
}

func boolean(name string, fallback bool, problems *[]string) bool {
	raw := lookup(name)
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		*problems = append(*problems, prefix+name+" must be true or false")
		return fallback
	}
	return v
}

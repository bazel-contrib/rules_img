// Package containerization is a client for the image and content services of
// Apple's container daemon (github.com/apple/container), which stores images
// with the Containerization framework (github.com/apple/containerization).
//
// It speaks the daemon's XPC protocol directly (see package xpc), mirroring
// ContainerXPC and ContainerImagesServiceClient: every request is an XPC
// dictionary carrying a route under "com.apple.container.xpc.route", and a
// failed request is a reply carrying a JSON {"code","message"} payload under
// "com.apple.container.xpc.error".
package containerization

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/xpc"
)

// ImagesServiceName is the Mach service of the container-core-images helper,
// which serves both the content store and the image store routes.
const ImagesServiceName = "com.apple.container.core.container-core-images"

// Protocol keys, from ContainerXPC.XPCMessage and ImagesServiceXPCKeys.
const (
	routeKey = "com.apple.container.xpc.route"
	errorKey = "com.apple.container.xpc.error"

	keyDigest            = "digest"
	keyDigests           = "digests"
	keyDirectory         = "directory"
	keyContentPath       = "contentPath"
	keyIngestSessionID   = "ingestSessionId"
	keyFilePath          = "filePath"
	keyImageReference    = "imageReference"
	keyImageNewReference = "imageNewReference"
	keyImageDescription  = "imageDescription"
	keyForceLoad         = "forceLoad"
	keyImageDescriptions = "imageDescriptions"
	keyRejectedMembers   = "rejectedMembers"
)

// Routes, from ImagesServiceXPCRoute.
const (
	routeContentGet            = "contentGet"
	routeContentIngestStart    = "contentIngestStart"
	routeContentIngestComplete = "contentIngestComplete"
	routeContentIngestCancel   = "contentIngestCancel"
	routeImageLoad             = "imageLoad"
	routeImageTag              = "imageTag"
)

// Annotation keys a Containerization ImageStore reads an image's reference
// from when loading an OCI layout, in order of preference.
const (
	AnnotationImageName           = "com.apple.containerization.image.name"
	AnnotationContainerdImageName = "io.containerd.image.name"
)

// Request timeouts, applied unless the caller's context ends sooner, so a
// daemon that stops answering cannot stall a load forever. Committing an
// ingest session renames blobs and loading an archive clones blobs within the
// content store, both of which scale with the image; everything else is a
// lookup.
const (
	defaultRequestTimeout = time.Minute
	bulkRequestTimeout    = 10 * time.Minute
)

func requestTimeout(route string) time.Duration {
	switch route {
	case routeContentIngestComplete, routeImageLoad:
		return bulkRequestTimeout
	default:
		return defaultRequestTimeout
	}
}

// probeDigest is looked up to check that the service is reachable. The
// sha256 of the empty string is a well-formed digest, so the daemon answers
// with the blob path or "not found" rather than rejecting the request.
const probeDigest = "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// Error is an error reported by the daemon, a serialized ContainerizationError.
type Error struct {
	Route   string
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("container daemon: %s: %s (%s)", e.Route, e.Message, e.Code)
}

// IsNotFound reports whether err is a daemon "notFound" error.
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == "notFound"
}

// ImageDescription is an image store entry: a reference and the descriptor of
// its root, which the Containerization ImageStore always makes an index.
type ImageDescription struct {
	Reference  string             `json:"reference"`
	Descriptor ocispec.Descriptor `json:"descriptor"`
}

// Client talks to the container-core-images service.
type Client struct {
	conn *xpc.Conn
}

// Connect connects to the container daemon and checks that it answers. When
// the daemon is not running (or not installed) the returned error wraps an
// *xpc.ConnectionError; on platforms without XPC it wraps xpc.ErrUnsupported.
func Connect(ctx context.Context) (*Client, error) {
	conn, err := xpc.Dial(ImagesServiceName)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn}
	if _, _, err := c.ContentPath(ctx, probeDigest); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

// Close closes the connection.
func (c *Client) Close() error {
	return c.conn.Close()
}

// request is a route plus string/bool fields.
type request struct {
	route   string
	strings map[string]string
	bools   map[string]bool
}

// send performs a request and returns the reply. The caller must close it.
func (c *Client) send(ctx context.Context, req request) (*xpc.Dictionary, error) {
	msg, err := xpc.NewDictionary()
	if err != nil {
		return nil, err
	}
	defer msg.Close()
	if err := msg.SetString(routeKey, req.route); err != nil {
		return nil, err
	}
	for k, v := range req.strings {
		if err := msg.SetString(k, v); err != nil {
			return nil, err
		}
	}
	for k, v := range req.bools {
		if err := msg.SetBool(k, v); err != nil {
			return nil, err
		}
	}
	timeout := requestTimeout(req.route)
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reply, err := c.conn.Send(reqCtx, msg)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("container daemon: %s: no reply within %s: %w", req.route, timeout, err)
		}
		return nil, err
	}
	if err := replyError(req.route, reply); err != nil {
		reply.Close()
		return nil, err
	}
	return reply, nil
}

func replyError(route string, reply *xpc.Dictionary) error {
	data, ok := reply.Data(errorKey)
	if !ok {
		return nil
	}
	return decodeError(route, data)
}

func decodeError(route string, data []byte) error {
	e := &Error{Route: route}
	if err := json.Unmarshal(data, e); err != nil {
		return fmt.Errorf("container daemon: %s: malformed error payload: %w", route, err)
	}
	return e
}

// ContentPath returns the path of a blob in the daemon's content store, and
// whether the store has it.
func (c *Client) ContentPath(ctx context.Context, digest string) (string, bool, error) {
	reply, err := c.send(ctx, request{route: routeContentGet, strings: map[string]string{keyDigest: digest}})
	if IsNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer reply.Close()
	path, ok := reply.String(keyContentPath)
	if !ok {
		return "", false, nil
	}
	return path, true, nil
}

// StartIngest opens an ingest session. Blobs written into the returned
// directory, each named by the hex encoding of its sha256 digest, are moved
// into the content store by CompleteIngest. The daemon does not verify blob
// contents, so the writer must.
func (c *Client) StartIngest(ctx context.Context) (id, dir string, err error) {
	reply, err := c.send(ctx, request{route: routeContentIngestStart})
	if err != nil {
		return "", "", err
	}
	defer reply.Close()
	id, ok := reply.String(keyIngestSessionID)
	if !ok {
		return "", "", fmt.Errorf("container daemon: %s: reply has no session id", routeContentIngestStart)
	}
	dir, ok = reply.String(keyDirectory)
	if !ok {
		return "", "", fmt.Errorf("container daemon: %s: reply has no ingest directory", routeContentIngestStart)
	}
	return id, dir, nil
}

// CompleteIngest moves the session's blobs into the content store, skipping
// blobs it already has, and returns the names of all blobs in the session.
func (c *Client) CompleteIngest(ctx context.Context, id string) ([]string, error) {
	reply, err := c.send(ctx, request{route: routeContentIngestComplete, strings: map[string]string{keyIngestSessionID: id}})
	if err != nil {
		return nil, err
	}
	defer reply.Close()
	var digests []string
	if data, ok := reply.Data(keyDigests); ok {
		if err := json.Unmarshal(data, &digests); err != nil {
			return nil, fmt.Errorf("container daemon: %s: decoding digests: %w", routeContentIngestComplete, err)
		}
	}
	return digests, nil
}

// CancelIngest discards an ingest session and the blobs written into it.
func (c *Client) CancelIngest(ctx context.Context, id string) error {
	reply, err := c.send(ctx, request{route: routeContentIngestCancel, strings: map[string]string{keyIngestSessionID: id}})
	if err != nil {
		return err
	}
	reply.Close()
	return nil
}

// LoadArchive imports the OCI layout tar at path, which the daemon reads
// itself, and registers the references in its index.json. Blobs the content
// store already has may be omitted from the archive: the import looks in the
// content store before the archive.
//
// The import copies every blob reachable from each index.json entry into a
// single ingest session, and fails when it copies a blob twice. An archive
// must therefore not have two entries that reach a common blob, including
// two entries for the same root; register further names with TagImage.
func (c *Client) LoadArchive(ctx context.Context, path string) ([]ImageDescription, error) {
	reply, err := c.send(ctx, request{
		route:   routeImageLoad,
		strings: map[string]string{keyFilePath: path},
		// Do not load archives with members the daemon refuses to extract.
		bools: map[string]bool{keyForceLoad: false},
	})
	if err != nil {
		return nil, err
	}
	defer reply.Close()
	var images []ImageDescription
	data, ok := reply.Data(keyImageDescriptions)
	if !ok {
		return nil, fmt.Errorf("container daemon: %s: reply has no image descriptions", routeImageLoad)
	}
	if err := json.Unmarshal(data, &images); err != nil {
		return nil, fmt.Errorf("container daemon: %s: decoding image descriptions: %w", routeImageLoad, err)
	}
	if data, ok := reply.Data(keyRejectedMembers); ok {
		var rejected []string
		if err := json.Unmarshal(data, &rejected); err == nil && len(rejected) > 0 {
			return images, fmt.Errorf("container daemon: %s: archive members rejected: %v", routeImageLoad, rejected)
		}
	}
	return images, nil
}

// TagImage points the reference newRef at the root that the existing
// reference points at, replacing any image previously named newRef.
func (c *Client) TagImage(ctx context.Context, existing, newRef string) (ImageDescription, error) {
	reply, err := c.send(ctx, request{route: routeImageTag, strings: map[string]string{
		keyImageReference:    existing,
		keyImageNewReference: newRef,
	}})
	if err != nil {
		return ImageDescription{}, err
	}
	defer reply.Close()
	var image ImageDescription
	data, ok := reply.Data(keyImageDescription)
	if !ok {
		return ImageDescription{}, fmt.Errorf("container daemon: %s: reply has no image description", routeImageTag)
	}
	if err := json.Unmarshal(data, &image); err != nil {
		return ImageDescription{}, fmt.Errorf("container daemon: %s: decoding image description: %w", routeImageTag, err)
	}
	return image, nil
}

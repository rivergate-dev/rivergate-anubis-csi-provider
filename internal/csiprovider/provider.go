package csiprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"

	rivergate "github.com/rivergate-dev/rivergate-sdk-go"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	providerapi "sigs.k8s.io/secrets-store-csi-driver/provider/v1alpha1"
)

const (
	serviceAccountTokensKey = "csi.storage.k8s.io/serviceAccount.tokens"
	maxObjects              = 64
	maxMountedBytes         = 1 << 20
)

var mountedFileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var providerNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,30}$`)

type Config struct {
	ServerURL  string
	Audience   string
	Name       string
	Version    string
	HTTPClient *http.Client
}

type Server struct {
	providerapi.UnimplementedCSIDriverProviderServer
	config Config
}

type objectSpec struct {
	Secret   string `json:"secret"`
	FileName string `json:"fileName"`
}

type serviceAccountToken struct {
	Token string `json:"token"`
}

type mountConfig struct {
	ClusterID    string
	Organization string
	Project      string
	Environment  string
	Objects      []objectSpec
	Token        string
}

func New(config Config) (*Server, error) {
	if config.ServerURL == "" || config.Audience == "" || !providerNamePattern.MatchString(config.Name) || config.Version == "" || config.HTTPClient == nil {
		return nil, errors.New("provider configuration is incomplete")
	}
	return &Server{config: config}, nil
}

func (s *Server) Version(context.Context, *providerapi.VersionRequest) (*providerapi.VersionResponse, error) {
	return &providerapi.VersionResponse{
		RuntimeName:    s.config.Name,
		RuntimeVersion: s.config.Version,
	}, nil
}

func (s *Server) Mount(ctx context.Context, request *providerapi.MountRequest) (*providerapi.MountResponse, error) {
	if request == nil {
		return nil, status.Error(codes.InvalidArgument, "mount request is required")
	}
	config, err := parseMountConfig(request.GetAttributes(), s.config.Audience)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "mount configuration is invalid")
	}
	mode, err := requestedFileMode(request.GetPermission())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "requested file permission is invalid")
	}
	seenNames := make(map[string]struct{}, len(config.Objects))
	for _, object := range config.Objects {
		if _, exists := seenNames[object.FileName]; exists {
			return nil, status.Error(codes.InvalidArgument, "mount contains duplicate file names")
		}
		seenNames[object.FileName] = struct{}{}
	}
	workloadToken, err := rivergate.ExchangeWorkloadToken(ctx, s.config.ServerURL, config.ClusterID, config.Token, s.config.HTTPClient)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "Rivergate workload authentication failed")
	}
	apiClient, err := rivergate.NewClient(s.config.ServerURL, workloadToken.AccessToken, rivergate.WithHTTPClient(s.config.HTTPClient))
	if err != nil {
		return nil, status.Error(codes.Internal, "Rivergate API client initialization failed")
	}

	response := &providerapi.MountResponse{}
	var totalBytes int
	for _, object := range config.Objects {
		metadata, err := apiClient.GetSecret(ctx, config.Organization, config.Project, config.Environment, object.Secret)
		if err != nil || metadata.Version < 1 {
			clearFiles(response.Files)
			return nil, status.Error(codes.PermissionDenied, "Rivergate secret is unavailable")
		}
		value, err := apiClient.GetSecretValue(ctx, config.Organization, config.Project, config.Environment, object.Secret, metadata.Version)
		if err != nil {
			clearFiles(response.Files)
			return nil, status.Error(codes.PermissionDenied, "Rivergate secret is unavailable")
		}
		contents := []byte(value)
		totalBytes += len(contents)
		if totalBytes > maxMountedBytes {
			clear(contents)
			clearFiles(response.Files)
			return nil, status.Error(codes.ResourceExhausted, "mounted secrets exceed the 1 MiB provider limit")
		}
		response.Files = append(response.Files, &providerapi.File{
			Path:     object.FileName,
			Mode:     mode,
			Contents: contents,
		})
		response.ObjectVersion = append(response.ObjectVersion, &providerapi.ObjectVersion{
			Id:      object.Secret + ":" + object.FileName,
			Version: fmt.Sprint(metadata.Version),
		})
	}
	return response, nil
}

func clearFiles(files []*providerapi.File) {
	for _, file := range files {
		clear(file.Contents)
	}
}

func requestedFileMode(raw string) (int32, error) {
	if raw == "" {
		return 0444, nil
	}
	var numeric int32
	if err := json.Unmarshal([]byte(raw), &numeric); err != nil {
		var value string
		if json.Unmarshal([]byte(raw), &value) != nil {
			value = raw
		}
		parsed, err := strconv.ParseInt(value, 10, 32)
		if err != nil {
			return 0, errors.New("invalid file permission")
		}
		numeric = int32(parsed)
	}
	if numeric < 0 || numeric > 511 {
		return 0, errors.New("invalid file permission")
	}
	return numeric, nil
}

func parseMountConfig(raw string, audience string) (mountConfig, error) {
	var attributes map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &attributes); err != nil {
		return mountConfig{}, errors.New("invalid attributes")
	}
	readString := func(key string) string {
		var value string
		_ = json.Unmarshal(attributes[key], &value)
		return value
	}
	config := mountConfig{
		ClusterID:    readString("clusterID"),
		Organization: readString("organization"),
		Project:      readString("project"),
		Environment:  readString("environment"),
	}
	if config.ClusterID == "" || len(config.ClusterID) > 128 || config.Organization == "" || config.Project == "" || config.Environment == "" {
		return mountConfig{}, errors.New("required Rivergate connection fields are missing")
	}
	objectsJSON := readString("objects")
	if objectsJSON == "" || len(objectsJSON) > 64*1024 || json.Unmarshal([]byte(objectsJSON), &config.Objects) != nil || len(config.Objects) == 0 || len(config.Objects) > maxObjects {
		return mountConfig{}, errors.New("invalid objects list")
	}
	for _, object := range config.Objects {
		if object.Secret == "" || len(object.Secret) > 253 || !mountedFileNamePattern.MatchString(object.FileName) || object.FileName == "." || object.FileName == ".." {
			return mountConfig{}, errors.New("invalid object entry")
		}
	}
	var tokens map[string]serviceAccountToken
	if err := json.Unmarshal(attributes[serviceAccountTokensKey], &tokens); err != nil {
		return mountConfig{}, errors.New("per-pod service account token is missing")
	}
	config.Token = tokens[audience].Token
	if config.Token == "" || len(config.Token) > 16*1024 {
		return mountConfig{}, errors.New("per-pod service account token is invalid")
	}
	return config, nil
}

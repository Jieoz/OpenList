package model

// PostUploadRequest is metadata only. Path is resolved by the authenticated handler.
type PostUploadRequest struct {
	Stage     string `json:"stage"`
	Session   string `json:"session"`
	SHA1      string `json:"sha1"`
	PreSHA1   string `json:"pre_sha1"`
	RangeSHA1 string `json:"range_sha1"`
	Path      string `json:"-"`
}
type postUploadContextKey struct{}

var PostUploadContextKey = postUploadContextKey{}

const PostUploadMaxSize int64 = 67108864

type PostUploadInfo struct {
	Stage     string            `json:"stage"`
	Session   string            `json:"session"`
	Expires   int64             `json:"expires"`
	UploadURL string            `json:"upload_url,omitempty"`
	Fields    map[string]string `json:"fields,omitempty"`
	Range     []int64           `json:"range,omitempty"`
	FileID    string            `json:"file_id,omitempty"`
}

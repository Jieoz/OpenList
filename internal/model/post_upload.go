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

// PostUploadMaxSize caps browser direct POST uploads. Aliyun OSS PostObject
// allows up to 5 GiB per object; we keep a 1 GiB safety margin for policy and
// transport variance. Larger files must use the 115 official client.
const PostUploadMaxSize int64 = 4294967296

type PostUploadInfo struct {
	Stage     string            `json:"stage"`
	Session   string            `json:"session"`
	Expires   int64             `json:"expires"`
	Deadline  int64             `json:"deadline,omitempty"`
	UploadURL string            `json:"upload_url,omitempty"`
	Fields    map[string]string `json:"fields,omitempty"`
	Range     []int64           `json:"range,omitempty"`
	FileID    string            `json:"file_id,omitempty"`
}

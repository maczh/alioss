package alioss

import (
	"strings"
	"time"
)

// Config 是阿里云 OSS 存储插件的完整配置，对应 application.yml 中 go.oss 节点。
//
// 多 bucket：buckets 为空时以 singleBucket 工作（单桶模式）；
// buckets 非空时通过 Get(name) 区分不同用途的桶（如公共读资源桶 / 私有文件桶）。
//
// 与七牛 Kodo 的核心差异：阿里云通过 endpoint（地域节点）定位服务，桶本身不需要单独绑定域名；
// 公有/私有由 ACL 控制，此处用 public 标记表示该桶是否为公共读（影响 Presign 是否直接拼 URL）。
type Config struct {
	// Enabled 是否启用（go.config.used 已包含 oss 时仍可用此开关二次控制）
	Enabled bool `yaml:"enabled"`
	// AccessKeyId 阿里云 AccessKey ID
	AccessKeyId string `yaml:"accessKeyId"`
	// AccessKeySecret 阿里云 AccessKey Secret
	AccessKeySecret string `yaml:"accessKeySecret"`
	// SecurityToken 可选，STS 临时凭证的 SecurityToken
	SecurityToken string `yaml:"securityToken"`
	// Endpoint 地域节点（必填），如 https://oss-cn-hangzhou.aliyuncs.com
	Endpoint string `yaml:"endpoint"`
	// Region 地域，如 cn-hangzhou；留空时自动从 endpoint 推断
	Region string `yaml:"region"`
	// UsePathStyle 是否使用路径风格寻址（https://endpoint/bucket/key），默认虚拟托管（https://bucket.endpoint/key）
	UsePathStyle bool `yaml:"usePathStyle"`
	// UseCName endpoint 是否为自定义域名（CNAME）
	UseCName bool `yaml:"useCName"`
	// RetryMaxAttempts 请求失败重试次数，默认 3
	RetryMaxAttempts int `yaml:"retryMaxAttempts"`
	// PresignExpiry 预签名 URL 默认有效期（秒），默认 3600
	PresignExpiry int `yaml:"presignExpiry"`
	// PartSize 分片上传单片大小（字节），<=0 使用 SDK 默认值
	PartSize int64 `yaml:"partSize"`
	// ParallelNum 分片上传并发数，<=0 使用 SDK 默认值
	ParallelNum int `yaml:"parallelNum"`
	// ResumeThreshold 超过该字节数启用分片上传，<=0 时走默认 100MB
	ResumeThreshold int64 `yaml:"resumeThreshold"`
	// SingleBucket 单桶模式桶名
	SingleBucket string `yaml:"singleBucket"`
	// Public 单桶模式是否公共读，默认 false（私有桶，Presign 生成签名 URL）
	Public bool `yaml:"public"`
	// DefaultContentType 单桶模式上传时未指定 ContentType 的默认值
	DefaultContentType string `yaml:"defaultContentType"`
	// Buckets 多桶配置
	Buckets []BucketConfig `yaml:"buckets"`
}

// BucketConfig 单个桶的配置
type BucketConfig struct {
	// Name 桶名（必填）
	Name string `yaml:"name"`
	// Public 是否为公共读桶，默认 false
	Public bool `yaml:"public"`
	// DefaultContentType 该桶上传时未指定 ContentType 时的默认值
	DefaultContentType string `yaml:"defaultContentType"`
}

// normalize 填充默认值
func (c *Config) normalize() {
	if c.Region == "" {
		c.Region = regionFromEndpoint(c.Endpoint)
	}
	if c.RetryMaxAttempts <= 0 {
		c.RetryMaxAttempts = 3
	}
	if c.PresignExpiry <= 0 {
		c.PresignExpiry = 3600
	}
	if c.PartSize < 0 {
		c.PartSize = 0
	}
	if c.ParallelNum < 0 {
		c.ParallelNum = 0
	}
	if c.ResumeThreshold < 0 {
		c.ResumeThreshold = 0
	}
}

// presignDuration 返回预签名有效期
func (c *Config) presignDuration() time.Duration {
	return time.Duration(c.PresignExpiry) * time.Second
}

// regionFromEndpoint 从 endpoint 推断 region。
// 支持 https://oss-cn-hangzhou.aliyuncs.com -> cn-hangzhou，
// 以及内网 endpoint（oss-cn-hangzhou-internal.aliyuncs.com）、自定义域名（无法推断时返回空）。
func regionFromEndpoint(endpoint string) string {
	if endpoint == "" {
		return ""
	}
	host := endpoint
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	if i := strings.Index(host, "."); i > 0 {
		host = host[:i]
	}
	host = strings.TrimSuffix(host, "-internal")
	if !strings.HasPrefix(host, "oss-") {
		// 自定义域名/非标准 endpoint，无法可靠推断
		return ""
	}
	return strings.TrimPrefix(host, "oss-")
}

// derefStr 安全取 *string 的值，nil 返回空串
func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

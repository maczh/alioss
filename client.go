package alioss

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	alioss "github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss/credentials"
	"github.com/sadlil/gologger"
	"gopkg.in/yaml.v3"
)

// ossClient 是阿里云 OSS 存储插件，实现 mgin.MginPlugin 接口。
//
// 用法：
//
//	mgin.UsePlugin("oss", oss.NewOSS())
//	// 或手动初始化：
//	o := oss.NewOSS()
//	o.Init(configBytes) // configBytes 为 go.oss 节点的 yaml 字节
//
// 业务侧取桶：
//
//	b := oss.GetOSS().Default()       // 默认桶
//	b := oss.GetOSS().Get("avatar")   // 指定桶
//	b.Upload(ctx, "users/1.png", data, "image/png")
type ossClient struct {
	cfg      *Config
	client   *alioss.Client
	buckets  map[string]*Bucket
	order    []string
	clientMu sync.RWMutex
}

var (
	instance *ossClient
	once     sync.Once
)

var logger = gologger.GetLogger()

// defaultResumeThreshold 当未配置 ResumeThreshold 时，超过该大小自动改用分片上传
const defaultResumeThreshold int64 = 100 * 1024 * 1024 // 100MB

// NewOSS 创建（或返回单例）阿里云 OSS 存储插件
func NewOSS() *ossClient {
	once.Do(func() {
		instance = &ossClient{buckets: make(map[string]*Bucket)}
	})
	return instance
}

// GetOSS 返回全局 ossClient 插件单例
func GetOSS() *ossClient {
	return NewOSS()
}

// Init 实现 mgin.MginPlugin 接口，解析配置并建立客户端。
// configData 为 go.oss 节点对应的 yaml 字节。
func (o *ossClient) Init(configData []byte) {
	o.clientMu.Lock()
	defer o.clientMu.Unlock()
	// Drop the previous generation before validating new configuration. A failed
	// reload must not leave callers using stale credentials or buckets.
	o.cfg = nil
	o.client = nil
	o.buckets = make(map[string]*Bucket)
	o.order = nil
	if len(configData) == 0 {
		logger.Error("[oss] 配置为空，未初始化")
		return
	}
	cfg := &Config{}
	if err := yaml.Unmarshal(configData, cfg); err != nil {
		logger.Error("[oss] 配置解析失败: " + err.Error())
		return
	}
	cfg.normalize()
	if cfg.AccessKeyId == "" || cfg.AccessKeySecret == "" {
		logger.Error("[oss] accessKeyId/accessKeySecret 未配置，OSS 插件未初始化")
		return
	}
	if cfg.Endpoint == "" {
		logger.Error("[oss] endpoint 未配置，OSS 插件未初始化")
		return
	}
	bucketNames := make([]string, 0, len(cfg.Buckets))
	if len(cfg.Buckets) == 0 {
		if cfg.SingleBucket == "" {
			logger.Error("[oss] 未配置 buckets 也未配置 singleBucket，OSS 插件未初始化")
			return
		}
		bucketNames = append(bucketNames, cfg.SingleBucket)
	} else {
		for _, b := range cfg.Buckets {
			if b.Name != "" {
				bucketNames = append(bucketNames, b.Name)
			}
		}
	}
	if len(bucketNames) == 0 {
		logger.Error("[oss] buckets 中没有有效桶名，OSS 插件未初始化")
		return
	}
	// 凭证（支持 STS 临时凭证）
	provider := credentials.NewStaticCredentialsProvider(cfg.AccessKeyId, cfg.AccessKeySecret)
	if cfg.SecurityToken != "" {
		provider = credentials.NewStaticCredentialsProvider(cfg.AccessKeyId, cfg.AccessKeySecret, cfg.SecurityToken)
	}
	ossCfg := alioss.Config{
		CredentialsProvider: provider,
		Endpoint:            alioss.Ptr(cfg.Endpoint),
		RetryMaxAttempts:    alioss.Ptr(cfg.RetryMaxAttempts),
	}
	if cfg.Region != "" {
		ossCfg.Region = alioss.Ptr(cfg.Region)
	}
	if cfg.UsePathStyle {
		ossCfg.UsePathStyle = alioss.Ptr(true)
	}
	if cfg.UseCName {
		ossCfg.UseCName = alioss.Ptr(true)
	}
	o.client = alioss.NewClient(&ossCfg)
	o.cfg = cfg

	// 构建桶客户端
	for _, name := range bucketNames {
		b := o.newBucket(name)
		o.buckets[name] = b
		o.order = append(o.order, name)
	}
	logger.Info("[oss] 存储插件已初始化, endpoint=" + cfg.Endpoint + ", 桶=" + strings.Join(bucketNames, ","))
}

// newBucket 为指定桶名构造客户端与上传管理器
func (o *ossClient) newBucket(name string) *Bucket {
	publicRead := false
	defaultCT := ""
	found := false
	for _, b := range o.cfg.Buckets {
		if b.Name == name {
			publicRead = b.Public
			defaultCT = b.DefaultContentType
			found = true
			break
		}
	}
	// 单桶模式从顶层取 public/defaultContentType
	if !found && name == o.cfg.SingleBucket {
		publicRead = o.cfg.Public
		defaultCT = o.cfg.DefaultContentType
	}
	opts := make([]func(*alioss.UploaderOptions), 0)
	if o.cfg.PartSize > 0 {
		ps := o.cfg.PartSize
		opts = append(opts, func(uo *alioss.UploaderOptions) { uo.PartSize = ps })
	}
	if o.cfg.ParallelNum > 0 {
		pn := o.cfg.ParallelNum
		opts = append(opts, func(uo *alioss.UploaderOptions) { uo.ParallelNum = pn })
	}
	return &Bucket{
		name:       name,
		publicRead: publicRead,
		defaultCT:  defaultCT,
		cfg:        o.cfg,
		client:     o.client,
		uploader:   o.client.NewUploader(opts...),
	}
}

// Default 返回默认桶（buckets 第一个，或 singleBucket）
func (o *ossClient) Default() *Bucket {
	o.clientMu.RLock()
	defer o.clientMu.RUnlock()
	if len(o.order) == 0 {
		return nil
	}
	return o.buckets[o.order[0]]
}

// Get 按桶名返回桶客户端，不存在返回 nil
func (o *ossClient) Get(name string) *Bucket {
	o.clientMu.RLock()
	defer o.clientMu.RUnlock()
	return o.buckets[name]
}

// Close 实现 mgin.MginPlugin 接口。OSS 客户端无持久连接，此处仅做清理。
func (o *ossClient) Close() {
	o.clientMu.Lock()
	o.buckets = make(map[string]*Bucket)
	o.order = nil
	o.clientMu.Unlock()
	logger.Info("[oss] 存储插件已关闭")
}

// Check 实现 mgin.MginPlugin 接口，对默认桶做一次 GetBucketInfo 探活。
func (o *ossClient) Check() error {
	b := o.Default()
	if b == nil {
		return errors.New("oss 未初始化")
	}
	return b.Check(context.Background())
}

// ---------------------------------------------------------------- Bucket

// Bucket 代表一个阿里云 OSS 桶的客户端，提供上传/下载/删除/列举/预签名/分片上传等操作。
type Bucket struct {
	name       string
	publicRead bool
	defaultCT  string
	cfg        *Config
	client     *alioss.Client
	uploader   *alioss.Uploader
}

// Name 返回桶名
func (b *Bucket) Name() string {
	if b == nil {
		return ""
	}
	return b.name
}

// IsPublicRead 是否公共读桶
func (b *Bucket) IsPublicRead() bool { return b != nil && b.publicRead }

// Check 探活：查询桶信息
func (b *Bucket) Check(ctx context.Context) error {
	if err := b.validate(); err != nil {
		return err
	}
	if err := validateContext(ctx); err != nil {
		return err
	}
	_, err := b.client.GetBucketInfo(ctx, &alioss.GetBucketInfoRequest{
		Bucket: alioss.Ptr(b.name),
	})
	return wrapErr(err)
}

// PutObject / Put 别名：上传字节
func (b *Bucket) Put(ctx context.Context, key string, data []byte, contentType string) error {
	if err := b.validate(); err != nil {
		return err
	}
	return b.Upload(ctx, key, bytes.NewReader(data), contentType)
}

// Upload 上传一个 Reader 内容到指定 key。
// contentType 为空时使用桶的默认类型，再为空时按扩展名推断，仍为空则 application/octet-stream。
// 内部按文件大小自动选择简单上传（PutObject）或分片上传（Uploader）。
func (b *Bucket) Upload(ctx context.Context, key string, body io.Reader, contentType string) error {
	if err := b.validate(); err != nil {
		return err
	}
	if isNilInterface(body) {
		return errors.New("oss upload body is nil")
	}
	if err := validateContext(ctx); err != nil {
		return err
	}
	if contentType == "" {
		contentType = b.resolveContentType(key)
	}
	reader, size, err := asBytesReader(body)
	if err != nil {
		return wrapErr(err)
	}
	req := &alioss.PutObjectRequest{
		Bucket:      alioss.Ptr(b.name),
		Key:         alioss.Ptr(key),
		ContentType: alioss.Ptr(contentType),
	}
	if b.shouldResume(size) {
		_, err := b.uploader.UploadFrom(ctx, req, reader)
		return wrapErr(err)
	}
	req.Body = reader
	req.ContentLength = alioss.Ptr(size)
	_, err = b.client.PutObject(ctx, req)
	return wrapErr(err)
}

// UploadBytes 便捷方法：直接上传字节切片
func (b *Bucket) UploadBytes(ctx context.Context, key string, data []byte, contentType string) error {
	return b.Put(ctx, key, data, contentType)
}

// Download 将指定 key 的内容写入 w（io.WriterAt）。SDK 内部自带签名，私有桶同样可直接读取。
func (b *Bucket) Download(ctx context.Context, key string, w io.WriterAt) error {
	if err := b.validate(); err != nil {
		return err
	}
	if isNilInterface(w) {
		return errors.New("oss download writer is nil")
	}
	if err := validateContext(ctx); err != nil {
		return err
	}
	res, err := b.client.GetObject(ctx, &alioss.GetObjectRequest{
		Bucket: alioss.Ptr(b.name),
		Key:    alioss.Ptr(key),
	})
	if err != nil {
		return wrapErr(err)
	}
	if res == nil || isNilInterface(res.Body) {
		return errors.New("oss get object returned an empty response")
	}
	defer res.Body.Close()
	aw := &writeAtWriter{w: w}
	if _, err := io.Copy(aw, res.Body); err != nil {
		return wrapErr(err)
	}
	return nil
}

// DownloadBytes 下载指定 key 的完整内容并返回字节切片。
func (b *Bucket) DownloadBytes(ctx context.Context, key string) ([]byte, error) {
	buf := &writeAtBuf{}
	if err := b.Download(ctx, key, buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Delete 删除指定 key。OSS 删除不存在的对象同样返回成功，故不存在不报错。
func (b *Bucket) Delete(ctx context.Context, key string) error {
	if err := b.validate(); err != nil {
		return err
	}
	if err := validateContext(ctx); err != nil {
		return err
	}
	_, err := b.client.DeleteObject(ctx, &alioss.DeleteObjectRequest{
		Bucket: alioss.Ptr(b.name),
		Key:    alioss.Ptr(key),
	})
	if err != nil {
		// OSS 删除不存在的对象通常也返回成功，此处做防御性兜底
		if isNotFound(err) {
			return nil
		}
		return wrapErr(err)
	}
	return nil
}

// Exists 判断 key 是否存在
func (b *Bucket) Exists(ctx context.Context, key string) (bool, error) {
	if err := b.validate(); err != nil {
		return false, err
	}
	if err := validateContext(ctx); err != nil {
		return false, err
	}
	exist, err := b.client.IsObjectExist(ctx, b.name, key)
	if err != nil {
		return false, wrapErr(err)
	}
	return exist, nil
}

// List 列举桶内对象，prefix 为前缀过滤，max 为最大返回数量（<=0 取 1000）。
// 返回的 ObjectInfo 含 Key/Size/LastModified/ETag；OSS 列举接口不返回 ContentType，故该字段为空。
func (b *Bucket) List(ctx context.Context, prefix string, max int32) ([]ObjectInfo, error) {
	if err := b.validate(); err != nil {
		return nil, err
	}
	if err := validateContext(ctx); err != nil {
		return nil, err
	}
	if max <= 0 {
		max = 1000
	}
	res, err := b.client.ListObjectsV2(ctx, &alioss.ListObjectsV2Request{
		Bucket:  alioss.Ptr(b.name),
		Prefix:  alioss.Ptr(prefix),
		MaxKeys: max,
	})
	if err != nil {
		return nil, wrapErr(err)
	}
	if res == nil {
		return nil, errors.New("oss list objects returned an empty response")
	}
	list := make([]ObjectInfo, 0, len(res.Contents))
	for _, o := range res.Contents {
		info := ObjectInfo{
			Key:  derefStr(o.Key),
			Size: o.Size,
			ETag: derefStr(o.ETag),
		}
		if o.LastModified != nil {
			info.LastModified = *o.LastModified
		}
		list = append(list, info)
	}
	return list, nil
}

// Presign 生成下载预签名 URL，有效期使用配置的 presignExpiry。
// 公共读桶直接拼接永久可访问的公开 URL；私有桶返回带签名的 URL。
func (b *Bucket) Presign(ctx context.Context, key string) (string, error) {
	if err := b.validate(); err != nil {
		return "", err
	}
	if err := validateContext(ctx); err != nil {
		return "", err
	}
	if b.publicRead {
		return b.publicURL(key), nil
	}
	res, err := b.client.Presign(ctx, &alioss.GetObjectRequest{
		Bucket: alioss.Ptr(b.name),
		Key:    alioss.Ptr(key),
	}, alioss.PresignExpires(b.cfg.presignDuration()))
	if err != nil {
		return "", wrapErr(err)
	}
	if res == nil {
		return "", errors.New("oss presign returned an empty response")
	}
	return res.URL, nil
}

// PresignUpload 生成上传预签名 URL（客户端直传），有效期使用配置的 presignExpiry。
func (b *Bucket) PresignUpload(ctx context.Context, key string) (string, error) {
	if err := b.validate(); err != nil {
		return "", err
	}
	if err := validateContext(ctx); err != nil {
		return "", err
	}
	res, err := b.client.Presign(ctx, &alioss.PutObjectRequest{
		Bucket: alioss.Ptr(b.name),
		Key:    alioss.Ptr(key),
	}, alioss.PresignExpires(b.cfg.presignDuration()))
	if err != nil {
		return "", wrapErr(err)
	}
	if res == nil {
		return "", errors.New("oss upload presign returned an empty response")
	}
	return res.URL, nil
}

// UploadMultipart 分片上传（适合超大文件）。返回最终 ETag。
// partSize <= 0 时使用配置或 SDK 默认分片大小。
func (b *Bucket) UploadMultipart(ctx context.Context, key, contentType string, body io.Reader, partSize int64) (string, error) {
	if err := b.validate(); err != nil {
		return "", err
	}
	if isNilInterface(body) {
		return "", errors.New("oss upload body is nil")
	}
	if err := validateContext(ctx); err != nil {
		return "", err
	}
	if contentType == "" {
		contentType = b.resolveContentType(key)
	}
	reader, _, err := asBytesReader(body)
	if err != nil {
		return "", wrapErr(err)
	}
	req := &alioss.PutObjectRequest{
		Bucket:      alioss.Ptr(b.name),
		Key:         alioss.Ptr(key),
		ContentType: alioss.Ptr(contentType),
	}
	opts := make([]func(*alioss.UploaderOptions), 0)
	if partSize > 0 {
		opts = append(opts, func(uo *alioss.UploaderOptions) { uo.PartSize = partSize })
	}
	res, err := b.uploader.UploadFrom(ctx, req, reader, opts...)
	if err != nil {
		return "", wrapErr(err)
	}
	if res == nil {
		return "", errors.New("oss multipart upload returned an empty response")
	}
	return derefStr(res.ETag), nil
}

// publicURL 拼接公共读桶的公开访问 URL
func (b *Bucket) publicURL(key string) string {
	ep := strings.TrimSuffix(b.cfg.Endpoint, "/")
	if b.cfg.UseCName {
		// 自定义域名已包含桶映射
		return ep + "/" + key
	}
	if b.cfg.UsePathStyle {
		return ep + "/" + b.name + "/" + key
	}
	// 虚拟托管风格：https://bucket.oss-cn-hangzhou.aliyuncs.com/key
	scheme := "https://"
	host := ep
	if i := strings.Index(host, "://"); i >= 0 {
		scheme = host[:i+3]
		host = host[i+3:]
	}
	return scheme + b.name + "." + host + "/" + key
}

// shouldResume 是否启用分片上传
func (b *Bucket) shouldResume(size int64) bool {
	if b.cfg.ResumeThreshold > 0 {
		return size > b.cfg.ResumeThreshold
	}
	return size > defaultResumeThreshold
}

// resolveContentType 推断内容类型
func (b *Bucket) resolveContentType(key string) string {
	if b.defaultCT != "" {
		return b.defaultCT
	}
	ext := strings.ToLower(filepath.Ext(key))
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	case ".pdf":
		return "application/pdf"
	case ".txt":
		return "text/plain"
	case ".html", ".htm":
		return "text/html"
	case ".json":
		return "application/json"
	case ".xml":
		return "application/xml"
	case ".zip":
		return "application/zip"
	case ".mp4":
		return "video/mp4"
	case ".mp3":
		return "audio/mpeg"
	case ".css":
		return "text/css"
	case ".js":
		return "application/javascript"
	default:
		return "application/octet-stream"
	}
}

// ObjectInfo 列举返回的对象摘要
type ObjectInfo struct {
	Key          string
	Size         int64
	LastModified time.Time
	ETag         string
	// ContentType OSS 列举接口不返回该字段，恒为空（如需可再调 HeadObject）
	ContentType string
}

// ---------------------------------------------------------------- 辅助

// asBytesReader 将任意 io.Reader 规整为 *bytes.Reader 及其长度。
// 已知长度的 *bytes.Reader / *bytes.Buffer 直接取长度；其余先读全到内存。
func asBytesReader(r io.Reader) (*bytes.Reader, int64, error) {
	if br, ok := r.(*bytes.Reader); ok {
		return br, int64(br.Len()), nil
	}
	if bb, ok := r.(*bytes.Buffer); ok {
		data := bb.Bytes()
		return bytes.NewReader(data), int64(len(data)), nil
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, 0, err
	}
	return bytes.NewReader(data), int64(len(data)), nil
}

// writeAtWriter 将 io.WriterAt 适配为 io.Writer（流式写入，不占额外内存）
type writeAtWriter struct {
	w   io.WriterAt
	off int64
}

func (a *writeAtWriter) Write(p []byte) (int, error) {
	if isNilInterface(a.w) {
		return 0, errors.New("oss download writer is nil")
	}
	if a.off < 0 || int64(len(p)) > int64(^uint64(0)>>1)-a.off {
		return 0, errors.New("oss download offset out of range")
	}
	n, err := a.w.WriteAt(p, a.off)
	if n < 0 || n > len(p) {
		return 0, errors.New("oss download writer returned an invalid write count")
	}
	a.off += int64(n)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	return n, err
}

// writeAtBuf 简单的可增长 WriteAt 缓冲，用于 DownloadBytes
type writeAtBuf struct {
	buf []byte
}

func (b *writeAtBuf) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || off > int64(^uint(0)>>1)-int64(len(p)) {
		return 0, errors.New("write offset out of range")
	}
	end := off + int64(len(p))
	if end > int64(len(b.buf)) {
		if int64(cap(b.buf)) < end {
			capacity := end
			if end <= int64(^uint(0)>>1)/2 {
				capacity = end * 2
			}
			nb := make([]byte, len(b.buf), int(capacity))
			copy(nb, b.buf)
			b.buf = nb
		}
		b.buf = b.buf[:end]
	}
	copy(b.buf[off:], p)
	return len(p), nil
}

func isNilInterface(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

func (b *writeAtBuf) Bytes() []byte { return b.buf }

// isNotFound 判断阿里云错误是否为「对象/桶不存在」
func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	var svcErr *alioss.ServiceError
	if errors.As(err, &svcErr) {
		return svcErr.StatusCode == 404 ||
			svcErr.Code == "NoSuchKey" ||
			svcErr.Code == "NoSuchBucket"
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "nosuchkey") ||
		strings.Contains(msg, "nosuchbucket") ||
		strings.Contains(msg, "404") ||
		strings.Contains(msg, "not found") ||
		strings.Contains(msg, "no such")
}

// wrapErr 将存储错误原样返回（统一收敛点，便于后续扩展错误包装）
func wrapErr(err error) error {
	if err == nil {
		return nil
	}
	return err
}

func (b *Bucket) validate() error {
	if b == nil || b.client == nil || b.cfg == nil || b.name == "" {
		return errors.New("oss bucket is not initialized")
	}
	return nil
}

func validateContext(ctx context.Context) error {
	if isNilInterface(ctx) {
		return errors.New("oss context is nil")
	}
	return nil
}

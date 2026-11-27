package alioss

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	alioss "github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
)

func TestConfigNormalize(t *testing.T) {
	c := &Config{Endpoint: "https://oss-cn-hangzhou.aliyuncs.com"}
	c.normalize()
	if c.Region != "cn-hangzhou" {
		t.Fatalf("Region 应从 endpoint 推断为 cn-hangzhou, got %s", c.Region)
	}
	if c.RetryMaxAttempts != 3 {
		t.Fatalf("RetryMaxAttempts 默认 3, got %d", c.RetryMaxAttempts)
	}
	if c.PresignExpiry != 3600 {
		t.Fatalf("PresignExpiry 默认 3600, got %d", c.PresignExpiry)
	}
	// 显式 region 不应被覆盖
	c2 := &Config{Endpoint: "https://oss-cn-hangzhou.aliyuncs.com", Region: "cn-shanghai"}
	c2.normalize()
	if c2.Region != "cn-shanghai" {
		t.Fatalf("显式 Region 不应被覆盖, got %s", c2.Region)
	}
}

func TestRegionFromEndpoint(t *testing.T) {
	cases := map[string]string{
		"https://oss-cn-hangzhou.aliyuncs.com":          "cn-hangzhou",
		"http://oss-cn-beijing.aliyuncs.com":            "cn-beijing",
		"https://oss-cn-shenzhen-internal.aliyuncs.com": "cn-shenzhen",
		"oss-cn-shanghai.aliyuncs.com":                  "cn-shanghai",
		"https://cdn.example.com":                       "", // 自定义域名无法推断
		"":                                              "",
	}
	for endpoint, want := range cases {
		if got := regionFromEndpoint(endpoint); got != want {
			t.Fatalf("regionFromEndpoint(%q) = %q, want %q", endpoint, got, want)
		}
	}
}

func TestPresignDuration(t *testing.T) {
	c := &Config{PresignExpiry: 600}
	if got := c.presignDuration(); got != 600*time.Second {
		t.Fatalf("presignDuration 应为 600s, got %v", got)
	}
}

func TestPublicURL(t *testing.T) {
	// 虚拟托管风格（默认）
	b := &Bucket{name: "mybucket", cfg: &Config{Endpoint: "https://oss-cn-hangzhou.aliyuncs.com"}}
	if got := b.publicURL("a/b.png"); got != "https://mybucket.oss-cn-hangzhou.aliyuncs.com/a/b.png" {
		t.Fatalf("虚拟托管 URL 错误, got %s", got)
	}
	// 路径风格
	b2 := &Bucket{name: "mybucket", cfg: &Config{Endpoint: "https://oss-cn-hangzhou.aliyuncs.com", UsePathStyle: true}}
	if got := b2.publicURL("a/b.png"); got != "https://oss-cn-hangzhou.aliyuncs.com/mybucket/a/b.png" {
		t.Fatalf("路径风格 URL 错误, got %s", got)
	}
	// 自定义域名
	b3 := &Bucket{name: "mybucket", cfg: &Config{Endpoint: "https://cdn.example.com/", UseCName: true}}
	if got := b3.publicURL("a/b.png"); got != "https://cdn.example.com/a/b.png" {
		t.Fatalf("CNAME URL 错误, got %s", got)
	}
	// endpoint 末尾斜杠处理
	b4 := &Bucket{name: "mybucket", cfg: &Config{Endpoint: "https://oss-cn-hangzhou.aliyuncs.com/", UsePathStyle: true}}
	if got := b4.publicURL("k.png"); got != "https://oss-cn-hangzhou.aliyuncs.com/mybucket/k.png" {
		t.Fatalf("末尾斜杠处理错误, got %s", got)
	}
}

func TestBucketResolveContentType(t *testing.T) {
	b := &Bucket{name: "test", defaultCT: ""}
	cases := map[string]string{
		"a.png":     "image/png",
		"b.jpg":     "image/jpeg",
		"b.jpeg":    "image/jpeg",
		"c.pdf":     "application/pdf",
		"d.json":    "application/json",
		"e.unknown": "application/octet-stream",
	}
	for k, want := range cases {
		if got := b.resolveContentType(k); got != want {
			t.Fatalf("%s 推断类型应为 %s, got %s", k, want, got)
		}
	}
	// 桶默认类型优先
	b2 := &Bucket{name: "test", defaultCT: "image/gif"}
	if got := b2.resolveContentType("x.unknown"); got != "image/gif" {
		t.Fatalf("应优先使用桶默认类型, got %s", got)
	}
}

func TestWriteAtBuf(t *testing.T) {
	buf := &writeAtBuf{}
	if n, err := buf.WriteAt([]byte("hello"), 0); n != 5 || err != nil {
		t.Fatalf("写入失败 n=%d err=%v", n, err)
	}
	if n, err := buf.WriteAt([]byte("world"), 5); n != 5 || err != nil {
		t.Fatalf("写入失败 n=%d err=%v", n, err)
	}
	if got := string(buf.Bytes()); got != "helloworld" {
		t.Fatalf("期望 helloworld, got %s", got)
	}
	buf.WriteAt([]byte("WORLD"), 5)
	if got := string(buf.Bytes()); got != "helloWORLD" {
		t.Fatalf("覆盖写后应为 helloWORLD, got %s", got)
	}
	buf2 := &writeAtBuf{}
	buf2.WriteAt([]byte("X"), 3)
	if len(buf2.Bytes()) != 4 {
		t.Fatalf("跳跃写后长度应为 4, got %d", len(buf2.Bytes()))
	}
}

func TestWriteAtWriter(t *testing.T) {
	buf := &writeAtBuf{}
	aw := &writeAtWriter{w: buf}
	aw.Write([]byte("foo"))
	aw.Write([]byte("bar"))
	if got := string(buf.Bytes()); got != "foobar" {
		t.Fatalf("流式写入应为 foobar, got %s", got)
	}
}

func TestAsBytesReader(t *testing.T) {
	src := bytes.NewReader([]byte("hello"))
	r, size, err := asBytesReader(src)
	if err != nil || r != src || size != 5 {
		t.Fatalf("*bytes.Reader 应原样返回, r==src=%v size=%d err=%v", r == src, size, err)
	}
	buf := bytes.NewBufferString("world")
	r, size, err = asBytesReader(buf)
	if err != nil || size != 5 || r.Len() != 5 {
		t.Fatalf("*bytes.Buffer 转换异常 size=%d err=%v", size, err)
	}
	r, size, err = asBytesReader(bytes.NewBufferString("1234567"))
	if err != nil || size != 7 {
		t.Fatalf("普通 reader 读全异常 size=%d err=%v", size, err)
	}
}

func TestIsNotFound(t *testing.T) {
	// ServiceError：404 / NoSuchKey / NoSuchBucket 判为不存在
	if !isNotFound(&alioss.ServiceError{StatusCode: 404, Code: "NoSuchKey"}) {
		t.Fatal("404 NoSuchKey 应判为不存在")
	}
	if !isNotFound(&alioss.ServiceError{StatusCode: 200, Code: "NoSuchBucket"}) {
		t.Fatal("NoSuchBucket 应判为不存在")
	}
	if isNotFound(&alioss.ServiceError{StatusCode: 403, Code: "AccessDenied"}) {
		t.Fatal("403 AccessDenied 不应判为不存在")
	}
	// 普通 error 走字符串匹配
	if !isNotFound(errors.New("NoSuchKey: The specified key does not exist")) {
		t.Fatal("字符串 NoSuchKey 应判为不存在")
	}
	if isNotFound(errors.New("connection refused")) {
		t.Fatal("连接错误不应判为不存在")
	}
	if isNotFound(nil) {
		t.Fatal("isNotFound(nil) 应为 false")
	}
}

func TestDerefStr(t *testing.T) {
	if got := derefStr(nil); got != "" {
		t.Fatalf("derefStr(nil) 应为空串, got %q", got)
	}
	s := "abc"
	if got := derefStr(&s); got != "abc" {
		t.Fatalf("derefStr(&s) 应为 abc, got %q", got)
	}
}

func TestUninitializedBucketOperationsReturnErrors(t *testing.T) {
	var bucket *Bucket
	if err := bucket.Check(nil); err == nil {
		t.Fatal("nil bucket Check 应返回错误")
	}
	if err := bucket.Put(nil, "key", nil, ""); err == nil {
		t.Fatal("nil bucket Put 应返回错误")
	}
	if _, err := bucket.UploadMultipart(nil, "key", "", nil, 0); err == nil {
		t.Fatal("nil bucket UploadMultipart 应返回错误")
	}
}

func TestInitializedBucketRejectsNilIO(t *testing.T) {
	bucket := &Bucket{name: "test", cfg: &Config{}}
	if err := bucket.Upload(nil, "key", nil, ""); err == nil {
		t.Fatal("nil upload body 应返回错误")
	}
	if _, err := bucket.UploadMultipart(nil, "key", "", nil, 0); err == nil {
		t.Fatal("nil multipart body 应返回错误")
	}
	if err := bucket.Download(nil, "key", nil); err == nil {
		t.Fatal("nil download writer 应返回错误")
	}
}

func TestInitInvalidConfigClearsPreviousState(t *testing.T) {
	o := &ossClient{buckets: map[string]*Bucket{"old": {name: "old"}}, order: []string{"old"}}
	o.Init([]byte("not: [valid"))
	if o.client != nil || o.cfg != nil || len(o.buckets) != 0 || len(o.order) != 0 {
		t.Fatalf("初始化失败后仍保留旧状态: client=%v cfg=%v buckets=%v order=%v", o.client, o.cfg, o.buckets, o.order)
	}
}

func TestWriteAtBufRejectsInvalidOffsets(t *testing.T) {
	buf := &writeAtBuf{}
	for _, off := range []int64{-1, int64(^uint(0) >> 1)} {
		if _, err := buf.WriteAt([]byte("x"), off); err == nil {
			t.Fatalf("WriteAt(%d) 应拒绝非法偏移", off)
		}
	}
}

func TestIsNilInterface(t *testing.T) {
	var reader *bytes.Reader
	var writer *writeAtBuf
	if !isNilInterface(reader) || !isNilInterface(writer) || isNilInterface(bytes.NewReader(nil)) {
		t.Fatal("typed nil 检查结果错误")
	}
}

type shortWriterAt struct{}

func (shortWriterAt) WriteAt(p []byte, _ int64) (int, error) { return len(p) - 1, nil }

type invalidCountWriterAt struct{}

func (invalidCountWriterAt) WriteAt(p []byte, _ int64) (int, error) { return len(p) + 1, nil }

func TestWriteAtWriterValidatesWriterResults(t *testing.T) {
	short := &writeAtWriter{w: shortWriterAt{}}
	if n, err := short.Write([]byte("abc")); n != 2 || !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write 应返回 io.ErrShortWrite，n=%d err=%v", n, err)
	}
	invalid := &writeAtWriter{w: invalidCountWriterAt{}}
	if _, err := invalid.Write([]byte("abc")); err == nil {
		t.Fatal("非法写入计数应返回错误")
	}
	var nilWriter *writeAtBuf
	if _, err := (&writeAtWriter{w: nilWriter}).Write([]byte("x")); err == nil {
		t.Fatal("typed nil writer 应返回错误")
	}
}

func TestValidateContextRejectsNil(t *testing.T) {
	if validateContext(nil) == nil {
		t.Fatal("nil context 应返回错误")
	}
	var ctx *testContext
	if validateContext(ctx) == nil {
		t.Fatal("typed nil context 应返回错误")
	}
	if err := validateContext(context.Background()); err != nil {
		t.Fatalf("有效 context 不应报错: %v", err)
	}
}

type testContext struct{}

func (*testContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (*testContext) Done() <-chan struct{}       { return nil }
func (*testContext) Err() error                  { return nil }
func (*testContext) Value(any) any               { return nil }

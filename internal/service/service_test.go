package service_test

import (
	"errors"
	"os"
	"sort"
	"strings"
	"testing"

	"minidist/internal/kv"
	"minidist/internal/model"
	"minidist/internal/service"
)

// 编译期断言：kv.Store 满足 service.Store，kv 里一行声明都不需要。
var _ service.Store = (*kv.Store)(nil)

// fakeStore 证明 service 不依赖 kv——只要有这四个方法就算实现了接口。
type fakeStore struct{ m map[string]string }

// failingStore 让每个写操作都失败，用来测"存储错误"的传播。
type failingStore struct{ err error }

func newFake() *fakeStore { return &fakeStore{m: map[string]string{}} }

func (f *fakeStore) Put(k, v string) error         { f.m[k] = v; return nil }
func (f *fakeStore) Get(k string) (string, bool)   { v, ok := f.m[k]; return v, ok }
func (f *fakeStore) Delete(k string) (bool, error) { _, ok := f.m[k]; delete(f.m, k); return ok, nil }
func (f *fakeStore) Len() int                      { return len(f.m) }

// Scan 的行为要和真实 store 一致：前缀过滤、按 key 升序、limit 截断。
// 如果这里"随便返回"，service 层的测试就失去意义。
func (f *fakeStore) Scan(prefix string, limit int) ([]model.Entry, error) {
	out := make([]model.Entry, 0, len(f.m))
	for k, v := range f.m {
		if prefix == "" || strings.HasPrefix(k, prefix) {
			out = append(out, model.Entry{Key: k, Value: v})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f failingStore) Put(string, string) error    { return f.err }
func (f failingStore) Get(string) (string, bool)   { return "", false }
func (f failingStore) Delete(string) (bool, error) { return false, f.err }
func (f failingStore) Len() int                    { return 0 }
func (f failingStore) Scan(string, int) ([]model.Entry, error) {
	return nil, f.err
}

func TestPutValidation(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		value   string
		wantErr error
	}{
		{"ok", "name", "alice", nil},
		{"empty key", "", "v", service.ErrInvalidKey},
		{"key too long", strings.Repeat("k", service.MaxKeyLen+1), "v", service.ErrInvalidKey},
		{"space in key", "a b", "v", service.ErrInvalidKey},
		{"value too large", "k", strings.Repeat("v", service.MaxValueLen+1), service.ErrTooLarge},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := service.New(newFake()) // 每个用例一个干净实例
			err := svc.Put(tt.key, tt.value)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Put(%q, ...) error = %v, want %v", tt.key, err, tt.wantErr)
			}
		})
	}
}

func TestRoundTrip(t *testing.T) {
	svc := service.New(newFake())

	if err := svc.Put("name", "alice"); err != nil {
		t.Fatalf("Put: %v", err)
	}

	v, err := svc.Get("name")
	if err != nil || v != "alice" {
		t.Fatalf("Get = %q, %v; want %q, nil", v, err, "alice")
	}

	if err := svc.Delete("name"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if _, err := svc.Get("name"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("Get after delete = %v, want ErrNotFound", err)
	}
}

func TestDeleteMissing(t *testing.T) {
	svc := service.New(newFake())
	if err := svc.Delete("nope"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("Delete missing = %v, want ErrNotFound", err)
	}
}

func TestStorageFailure(t *testing.T) {
	base := os.ErrPermission
	svc := service.New(failingStore{err: base})

	err := svc.Put("k", "v")

	if !errors.Is(err, service.ErrStorage) {
		t.Fatalf("应为存储错误: %v", err)
	}
	if !errors.Is(err, base) {
		t.Fatalf("根因链断了: %v", err) // ← 验证第二个 %w
	}
}

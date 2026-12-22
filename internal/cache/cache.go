// Package cache — персистентный TTL-кэш поверх bbolt: entry, счётчики,
// cull старейших по времени сохранения, purge по классу.
package cache

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Buckets.
var (
	bktEntries  = []byte("entries")  // ключ → JSON Entry
	bktStoredAt = []byte("storedat") // "%020d|ключ" → пусто (индекс cull'а)
	bktMeta     = []byte("meta")     // счётчики, used, count, версия upstream
)

// ErrTooLarge — запись крупнее лимита кэша не сохраняется.
var ErrTooLarge = errors.New("cache entry exceeds size limit")

// Entry — кэш-запись ответа upstream.
type Entry struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	AllowOrigin string `json:"allow_origin"`          // ACAO upstream: pass-through и хранение
	Location    string `json:"location,omitempty"`    // 3xx: цель redirect'а
	RetryAfter  string `json:"retry_after,omitempty"` // 429/5xx: hint повтора
	Body        []byte `json:"body"`
	StoredAt    int64  `json:"stored_at"` // unix seconds
	Class       string `json:"class"`
	TTL         int64  `json:"ttl_sec"` // зафиксирован при сохранении
	Version     string `json:"version"` // версия upstream на момент сохранения
}

// Age — возраст записи в секундах.
func (e *Entry) Age(now time.Time) int64 {
	return int64(now.Sub(time.Unix(e.StoredAt, 0)).Seconds())
}

// Stats — снимок состояния кэша для /admin/stats.
type Stats struct {
	Hits         uint64 `json:"hits"`
	Misses       uint64 `json:"misses"`
	StaleServed  uint64 `json:"stale_served"`
	Updating     uint64 `json:"updating"`
	Coalesced    uint64 `json:"coalesced"`
	Fallback     uint64 `json:"fallback"`
	UpstreamErrs uint64 `json:"upstream_errors"`
	UsedBytes    int64  `json:"used_bytes"`
	LimitBytes   int64  `json:"limit_bytes"`
	Entries      int    `json:"entries"`
	UpstreamVer  string `json:"upstream_version"`
}

// Cache — обёртка bbolt.
type Cache struct {
	db    *bolt.DB
	limit int64
}

// Open — открытие/создание файла кэша.
func Open(path string, limit int64) (*Cache, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("open cache: %w", err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bktEntries, bktStoredAt, bktMeta} {
			if _, e := tx.CreateBucketIfNotExists(name); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init cache buckets: %w", err)
	}
	return &Cache{db: db, limit: limit}, nil
}

// Close — закрытие файла.
func (c *Cache) Close() error { return c.db.Close() }

// Limit — предел размера кэша в байтах.
func (c *Cache) Limit() int64 { return c.limit }

// Get — запись по ключу.
func (c *Cache) Get(key string) (*Entry, bool) {
	var entry *Entry
	_ = c.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktEntries).Get([]byte(key))
		if raw == nil {
			return nil
		}
		var e Entry
		if e := json.Unmarshal(raw, &e); e != nil {
			return nil
		}
		entry = &e
		return nil
	})
	return entry, entry != nil
}

// Put — сохранение записи (IndexedAt уже заполнен вызывающим), затем cull
// при превышении лимита. Запись крупнее лимита не сохраняется (ErrTooLarge).
func (c *Cache) Put(key string, e *Entry) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode entry: %w", err)
	}
	if int64(len(raw)) > c.limit {
		return ErrTooLarge
	}
	return c.db.Update(func(tx *bolt.Tx) error {
		entries := tx.Bucket(bktEntries)
		idx := tx.Bucket(bktStoredAt)
		meta := tx.Bucket(bktMeta)

		// Замена существующей записи: старый вклад снимается.
		if old := entries.Get([]byte(key)); old != nil {
			var oe Entry
			if json.Unmarshal(old, &oe) == nil {
				addUsed(meta, -int64(len([]byte(key))+len(old)))
				incCount(meta, -1)
				if e := idx.Delete(indexKey(oe.StoredAt, key)); e != nil {
					return e
				}
			}
		}
		if e := entries.Put([]byte(key), raw); e != nil {
			return e
		}
		if e := idx.Put(indexKey(e.StoredAt, key), nil); e != nil {
			return e
		}
		addUsed(meta, int64(len([]byte(key))+len(raw)))
		incCount(meta, 1)
		if e.Version != "" {
			if e := meta.Put([]byte("version"), []byte(e.Version)); e != nil {
				return e
			}
		}
		return cull(tx, c.limit)
	})
}

// cull — вытеснение старейших по stored_at до used <= limit.
// Выполняется внутри Update-транзакции.
func cull(tx *bolt.Tx, limit int64) error {
	meta := tx.Bucket(bktMeta)
	used := getI64(meta, []byte("used"))
	if used <= limit {
		return nil
	}
	entries := tx.Bucket(bktEntries)
	idx := tx.Bucket(bktStoredAt)

	var victims [][]byte // ключи storedat-индекса
	cursor := idx.Cursor()
	for k, _ := cursor.First(); k != nil && used > limit; k, _ = cursor.Next() {
		entryKey := entryKeyOf(k)
		raw := entries.Get(entryKey)
		if raw == nil {
			victims = append(victims, bytes.Clone(k))
			continue
		}
		var e Entry
		if json.Unmarshal(raw, &e) != nil {
			victims = append(victims, bytes.Clone(k))
			continue
		}
		used -= int64(len(entryKey) + len(raw))
		victims = append(victims, bytes.Clone(k))
	}
	for _, ik := range victims {
		entryKey := entryKeyOf(ik)
		if raw := entries.Get(entryKey); raw != nil {
			if e := entries.Delete(entryKey); e != nil {
				return e
			}
			addUsed(meta, -int64(len(entryKey)+len(raw)))
			incCount(meta, -1)
		}
		if e := idx.Delete(ik); e != nil {
			return e
		}
	}
	return nil
}

// Purge — удаление записей класса ("" — всех). Возвращает число удалённых.
func (c *Cache) Purge(class string) (int, error) {
	removed := 0
	err := c.db.Update(func(tx *bolt.Tx) error {
		entries := tx.Bucket(bktEntries)
		idx := tx.Bucket(bktStoredAt)
		meta := tx.Bucket(bktMeta)
		type victim struct {
			entryKey, idxKey []byte
			raw              []byte
		}
		var victims []victim
		cursor := entries.Cursor()
		for k, v := cursor.First(); k != nil; k, v = cursor.Next() {
			var e Entry
			if json.Unmarshal(v, &e) != nil {
				continue
			}
			if class != "" && e.Class != class {
				continue
			}
			victims = append(victims, victim{
				entryKey: bytes.Clone(k),
				idxKey:   indexKey(e.StoredAt, string(k)),
				raw:      bytes.Clone(v),
			})
		}
		for _, vc := range victims {
			if e := entries.Delete(vc.entryKey); e != nil {
				return e
			}
			if e := idx.Delete(vc.idxKey); e != nil {
				return e
			}
			addUsed(meta, -int64(len(vc.entryKey)+len(vc.raw)))
			incCount(meta, -1)
			removed++
		}
		return nil
	})
	return removed, err
}

// Stats — снимок состояния.
func (c *Cache) Stats() Stats {
	st := Stats{LimitBytes: c.limit}
	_ = c.db.View(func(tx *bolt.Tx) error {
		meta := tx.Bucket(bktMeta)
		st.Hits = getU64(meta, []byte("hits"))
		st.Misses = getU64(meta, []byte("misses"))
		st.StaleServed = getU64(meta, []byte("stale"))
		st.Updating = getU64(meta, []byte("updating"))
		st.Coalesced = getU64(meta, []byte("coalesced"))
		st.Fallback = getU64(meta, []byte("fallback"))
		st.UpstreamErrs = getU64(meta, []byte("upstream_errors"))
		st.UsedBytes = getI64(meta, []byte("used"))
		st.Entries = int(getI64(meta, []byte("count")))
		if v := meta.Get([]byte("version")); v != nil {
			st.UpstreamVer = string(v)
		}
		return nil
	})
	return st
}

// Inc — инкремент счётчика по имени.
func (c *Cache) Inc(name string) error {
	return c.db.Update(func(tx *bolt.Tx) error {
		incU64(tx.Bucket(bktMeta), []byte(name), 1)
		return nil
	})
}

// indexKey — ключ индекса cull'а: unix-время с ведущими нулями | ключ записи.
func indexKey(storedAt int64, key string) []byte {
	return []byte(fmt.Sprintf("%020d|%s", storedAt, key))
}

// entryKeyOf — ключ записи из ключа индекса.
func entryKeyOf(indexKeyBytes []byte) []byte {
	if pos := bytes.IndexByte(indexKeyBytes, '|'); pos >= 0 {
		return indexKeyBytes[pos+1:]
	}
	return indexKeyBytes
}

func getU64(b *bolt.Bucket, k []byte) uint64 {
	v := b.Get(k)
	if v == nil {
		return 0
	}
	n, _ := binary.Uvarint(v)
	return n
}

func getI64(b *bolt.Bucket, k []byte) int64 {
	v := b.Get(k)
	if v == nil {
		return 0
	}
	n, _ := binary.Varint(v)
	return n
}

func incU64(b *bolt.Bucket, k []byte, delta uint64) {
	v := getU64(b, k) + delta
	buf := make([]byte, binary.MaxVarintLen64)
	n := binary.PutUvarint(buf, v)
	_ = b.Put(k, buf[:n]) // счётчик не критичен к ошибке записи
}

func addUsed(b *bolt.Bucket, delta int64) {
	v := getI64(b, []byte("used")) + delta
	if v < 0 {
		v = 0
	}
	buf := make([]byte, binary.MaxVarintLen64)
	n := binary.PutVarint(buf, v)
	_ = b.Put([]byte("used"), buf[:n])
}

func incCount(b *bolt.Bucket, delta int64) {
	v := getI64(b, []byte("count")) + delta
	if v < 0 {
		v = 0
	}
	buf := make([]byte, binary.MaxVarintLen64)
	n := binary.PutVarint(buf, v)
	_ = b.Put([]byte("count"), buf[:n])
}

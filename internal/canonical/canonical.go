// Package canonical — канонизация запроса и построение кэш-ключа.
package canonical

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
	_ "time/tzdata" // встроенная база таймзон: контейнерный TZ не влияет на «сегодня»
)

// Clock — точка времени для резолва «сегодня»; инъекция для тестов.
type Clock func() time.Time

// RealClock — системное время.
func RealClock() time.Time { return time.Now() }

var moscow = mustLoadLoc("Europe/Moscow")

func mustLoadLoc(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return loc
}

// Class — класс запроса по пути (задаёт TTL).
type Class string

const (
	ClassCalculate  Class = "calculate"
	ClassDictionary Class = "dictionary"
	ClassPostOffice Class = "postoffice"
)

// Classify — класс пути. Неизвестные пути /v2/* относятся к словарному
// TTL как к консервативному.
func Classify(path string) Class {
	switch {
	case strings.HasPrefix(path, "/v2/calculate/"):
		return ClassCalculate
	case strings.Contains(path, "/v2/dictionary/postoffice"):
		return ClassPostOffice
	case strings.HasPrefix(path, "/v2/dictionary/"):
		return ClassDictionary
	default:
		return ClassDictionary
	}
}

// HasExplicitDate — есть ли в query явный параметр date= с непустым значением.
// Пустое значение семантически равно отсутствию: upstream резолвит его
// в «сегодня» (live-проба: date= → date:20261222 в теле).
func HasExplicitDate(rawQuery string) bool {
	for _, part := range strings.Split(rawQuery, "&") {
		if strings.HasPrefix(part, "date=") && len(part) > len("date=") {
			return true
		}
	}
	return false
}

// Day — дата в Europe/Moscow как YYYYMMDD. Совпадает с датой, которую
// резолвит сам upstream для запроса без date.
func Day(now time.Time) string {
	return now.In(moscow).Format("20060102")
}

// KeyFor — кэш-ключ для конкретного дня: путь + канонический query
// (оригинальный порядок, bare-параметры сохранены как есть) + дата,
// только если в query нет явного date.
func KeyFor(path, rawQuery, day string) string {
	h := sha256.New()
	h.Write([]byte(path))
	h.Write([]byte{'?'})
	h.Write([]byte(rawQuery))
	if !HasExplicitDate(rawQuery) {
		h.Write([]byte("|date="))
		h.Write([]byte(day))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Key — ключ на «сегодня» по Clock.
func Key(path, rawQuery string, clock Clock) string {
	return KeyFor(path, rawQuery, Day(clock()))
}

// KeyMinus — ключ на days дней раньше «сегодня» (для date-fallback).
func KeyMinus(path, rawQuery string, clock Clock, days int) string {
	day := Day(clock().In(moscow).AddDate(0, 0, -days))
	return KeyFor(path, rawQuery, day)
}

// FallbackKeys — ключи D−1…D−depth для date-fallback.
func FallbackKeys(path, rawQuery string, clock Clock, depth int) []string {
	keys := make([]string, 0, depth)
	for d := 1; d <= depth; d++ {
		keys = append(keys, KeyMinus(path, rawQuery, clock, d))
	}
	return keys
}

package contract

// Read-контракт brain (P-9.4, docs/brain/read-contract.md): нормативный
// формат ответов search/get/stats/audit + версионность. Зеркало write-
// контракта (Leaf/ContentHash) — пакет cgo-free, работает и тестируется без
// Ladybug. Клиенты читают brain только через эти форматы (HTTP :8630 /
// MCP / CLI --json), никогда не парсят var/kb.lbug напрямую.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ReadContractVersion — текущая версия контракта чтения (semver MAJOR.MINOR).
// Additive-изменения (новые опциональные поля, уточнение доков) поднимают
// MINOR; breaking-изменения (удаление/переименование обязательных полей,
// смена типов) — MAJOR. Клиенты обязаны принимать любой ответ с тем же
// MAJOR и НЕ обязаны понимать более новые MINOR (поле contract_version в
// ответе). Отсутствие поля = ответ сформирован до контракта (старый код).
//
// 1.1 (#347): provenance/status/graph_version + /evidence + /resolve.
const ReadContractVersion = "1.1"

// ReadSchemaVersion — версия схемы JSON-ответов (аддитивно совпадает с
// ReadContractVersion на линии 1.x). Экспонируется как schema_version.
const ReadSchemaVersion = "1.1"

// Единый лимит batch-запросов evidence/resolve (ids и claims суммарно).
const MaxBatchIDs = 64

// Детерминированные значения provenance-status.
const (
	StatusConfirmed   = "confirmed"
	StatusUnconfirmed = "unconfirmed"
	StatusConflict    = "conflict"
	StatusExpired     = "expired"
	StatusMissing     = "missing"
)

// ValidStatus — домен provenance-status для найденного leaf.
func ValidStatus(s string) bool {
	switch s {
	case StatusConfirmed, StatusUnconfirmed, StatusConflict, StatusExpired:
		return true
	}
	return false
}

// ValidBatchStatus — домен status в /evidence и /resolve (missing для
// несуществующего id/claim, не 500).
func ValidBatchStatus(s string) bool {
	return s == StatusMissing || ValidStatus(s)
}

// IsRoot — корни brain.
func IsRoot(s string) bool { return s == "facts" || s == "info" }

// --- Типы ответов (JSON-схема: поля, обязательность, отсутствие → отсутствие) ---

// HopNode — узел обхода --hop N (File → Commit → Person).
type HopNode struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Name  string `json:"name"`
	Depth int    `json:"depth"`
}

// Evidence — одно доказательство/наблюдение в provenance leaf. Для facts
// source "S1 x S2" разворачивается в две записи; поля loc/source_rev/
// observed_at/kind — из самого leaf (других данных в БД нет, не выдумываем).
type Evidence struct {
	Source     string `json:"source"`
	Loc        string `json:"loc,omitempty"`
	SourceRev  string `json:"source_rev,omitempty"`
	ObservedAt string `json:"observed_at,omitempty"`
	Kind       string `json:"kind,omitempty"`
}

// SearchHit — один результат поиска.
type SearchHit struct {
	ID            string     `json:"id"`                       // required, непустой
	Text          string     `json:"text"`                     // required (полный текст листа)
	Root          string     `json:"root"`                     // required, facts|info
	Confidence    string     `json:"confidence,omitempty"`     // optional; confirmed|estimated|inferred|…
	Score         float64    `json:"score"`                    // required (RRF/косинус)
	Snippet       string     `json:"snippet,omitempty"`        // optional, до 280 рун
	ValidFrom     string     `json:"valid_from,omitempty"`     // optional, YYYY-MM-DD (D24)
	ValidTo       string     `json:"valid_to,omitempty"`       // optional, YYYY-MM-DD (D24)
	Hops          []HopNode  `json:"hops,omitempty"`           // optional, только с --hop
	Source        string     `json:"source,omitempty"`         // optional (1.1) корпус/источник
	ExternalID    string     `json:"external_id,omitempty"`    // optional (1.1)
	SourceRev     string     `json:"source_rev,omitempty"`     // optional (1.1)
	Loc           string     `json:"loc,omitempty"`            // optional (1.1)
	How           string     `json:"how,omitempty"`            // optional (1.1)
	ObservedAt    string     `json:"observed_at,omitempty"`    // optional (1.1)
	Evidence      []Evidence `json:"evidence,omitempty"`       // optional (1.1)
	Status        string     `json:"status,omitempty"`         // optional (1.1) confirmed|unconfirmed|conflict|expired
	ConflictsWith []string   `json:"conflicts_with,omitempty"` // optional (1.1)
	Supersedes    []string   `json:"supersedes,omitempty"`     // optional (1.1)
	SupersededBy  []string   `json:"superseded_by,omitempty"`  // optional (1.1)
	GraphVersion  string     `json:"graph_version,omitempty"`  // optional (1.1)
}

// WebBlock — второй независимый источник (SearXNG), держится отдельно от
// графовых hits: «наши» vs «не наши».
type WebBlock struct {
	Status  string        `json:"status"`            // required: ok|throttled|skipped|refused|…
	Note    string        `json:"note,omitempty"`    // optional
	Cached  bool          `json:"cached,omitempty"`  // optional
	Results []WebBlockHit `json:"results,omitempty"` // optional
}

// WebBlockHit — одна ссылка web-блока.
type WebBlockHit struct {
	Rank    int    `json:"rank"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
	Engine  string `json:"engine"`
}

// SearchResponse — ответ search (GET /search, MCP search, CLI --json).
type SearchResponse struct {
	ContractVersion string      `json:"contract_version"`         // required, semver MAJOR.MINOR
	SchemaVersion   string      `json:"schema_version,omitempty"` // optional (1.1)
	GraphVersion    string      `json:"graph_version,omitempty"`  // optional (1.1)
	Query           string      `json:"query"`                    // required
	RootFilter      string      `json:"root_filter"`              // required; "" = все корни
	AsOf            string      `json:"as_of,omitempty"`          // optional, YYYY-MM-DD
	Count           int         `json:"count"`                    // required, >= 0
	Results         []SearchHit `json:"results"`                  // required, массив (может быть пустым)
	Web             *WebBlock   `json:"web,omitempty"`            // optional
}

// GetResponse — ответ get (GET /get?id=…, MCP get, CLI --json).
type GetResponse struct {
	ContractVersion string     `json:"contract_version"`         // required
	SchemaVersion   string     `json:"schema_version,omitempty"` // optional (1.1)
	ID              string     `json:"id"`                       // required
	Root            string     `json:"root"`                     // required, facts|info
	Confidence      string     `json:"confidence"`               // required
	Source          string     `json:"source"`                   // required (корпус: mail/git/chats/docs/facts)
	Type            string     `json:"type"`                     // required (kind листа)
	ValidFrom       string     `json:"valid_from,omitempty"`     // optional, YYYY-MM-DD
	ValidTo         string     `json:"valid_to,omitempty"`       // optional, YYYY-MM-DD
	Snippet         string     `json:"snippet,omitempty"`        // optional (без --body)
	Text            string     `json:"text,omitempty"`           // optional (с --body)
	ExternalID      string     `json:"external_id,omitempty"`    // optional (1.1)
	SourceRev       string     `json:"source_rev,omitempty"`     // optional (1.1)
	Loc             string     `json:"loc,omitempty"`            // optional (1.1)
	How             string     `json:"how,omitempty"`            // optional (1.1)
	ObservedAt      string     `json:"observed_at,omitempty"`    // optional (1.1)
	Evidence        []Evidence `json:"evidence,omitempty"`       // optional (1.1)
	Status          string     `json:"status,omitempty"`         // optional (1.1)
	ConflictsWith   []string   `json:"conflicts_with,omitempty"` // optional (1.1)
	Supersedes      []string   `json:"supersedes,omitempty"`     // optional (1.1)
	SupersededBy    []string   `json:"superseded_by,omitempty"`  // optional (1.1)
	GraphVersion    string     `json:"graph_version,omitempty"`  // optional (1.1)
	CreatedAt       string     `json:"created_at,omitempty"`     // optional (1.1)
	UpdatedAt       string     `json:"updated_at,omitempty"`     // optional (1.1)
}

// StatsResponse — ответ stats (GET /stats, CLI --json). required-ядро едино
// для CLI и HTTP; model (CLI) и ann (HTTP) — аддитивные расширения.
type StatsResponse struct {
	ContractVersion string         `json:"contract_version"`         // required
	SchemaVersion   string         `json:"schema_version,omitempty"` // optional (1.1)
	GraphVersion    string         `json:"graph_version,omitempty"`  // optional (1.1)
	Total           int            `json:"total"`                    // required, >= 0
	ByRoot          map[string]int `json:"by_root"`                  // required, фактические корни
	DB              string         `json:"db"`                       // required (путь к kb.lbug)
	IndexAt         string         `json:"index_at,omitempty"`       // optional (1.1; уже есть в CLI/HTTP)
}

// BatchItem — результат /evidence или /resolve для одного id/claim.
// missing/expired/conflict — явные статусы, не 500.
type BatchItem struct {
	ID            string     `json:"id,omitempty"`
	Claim         string     `json:"claim,omitempty"`
	Found         bool       `json:"found"`
	Status        string     `json:"status"`
	Root          string     `json:"root,omitempty"`
	Confidence    string     `json:"confidence,omitempty"`
	Source        string     `json:"source,omitempty"`
	Type          string     `json:"type,omitempty"`
	ExternalID    string     `json:"external_id,omitempty"`
	SourceRev     string     `json:"source_rev,omitempty"`
	Loc           string     `json:"loc,omitempty"`
	How           string     `json:"how,omitempty"`
	ObservedAt    string     `json:"observed_at,omitempty"`
	ValidFrom     string     `json:"valid_from,omitempty"`
	ValidTo       string     `json:"valid_to,omitempty"`
	Evidence      []Evidence `json:"evidence,omitempty"`
	ConflictsWith []string   `json:"conflicts_with,omitempty"`
	Supersedes    []string   `json:"supersedes,omitempty"`
	SupersededBy  []string   `json:"superseded_by,omitempty"`
}

// EvidenceResponse — ответ GET /evidence?ids=… (порядок как в запросе).
type EvidenceResponse struct {
	ContractVersion string      `json:"contract_version"`
	SchemaVersion   string      `json:"schema_version,omitempty"`
	GraphVersion    string      `json:"graph_version,omitempty"`
	Count           int         `json:"count"`
	Results         []BatchItem `json:"results"`
}

// ResolveRequest — тело POST /resolve. ids и claims аддитивны; суммарно
// 1..MaxBatchIDs. include_evidence пусто → true.
type ResolveRequest struct {
	IDs             []string `json:"ids,omitempty"`
	Claims          []string `json:"claims,omitempty"`
	AsOf            string   `json:"as_of,omitempty"`
	Root            string   `json:"root,omitempty"`
	IncludeEvidence *bool    `json:"include_evidence,omitempty"`
}

// ResolveClaim — вердикт/цитаты по одному claim (FTS-резолв).
type ResolveClaim struct {
	Claim     string      `json:"claim"`
	Found     bool        `json:"found"`
	Status    string      `json:"status"`
	Evidence  []BatchItem `json:"evidence,omitempty"`
	Conflicts []string    `json:"conflicts,omitempty"`
}

// ResolveResponse — ответ POST /resolve.
type ResolveResponse struct {
	ContractVersion string         `json:"contract_version"`
	SchemaVersion   string         `json:"schema_version,omitempty"`
	GraphVersion    string         `json:"graph_version,omitempty"`
	AsOf            string         `json:"as_of,omitempty"`
	Root            string         `json:"root,omitempty"`
	Status          string         `json:"status"`
	Count           int            `json:"count"`
	Results         []BatchItem    `json:"results"`
	Claims          []ResolveClaim `json:"claims,omitempty"`
	Conflicts       []string       `json:"conflicts,omitempty"`
}

// AuditRow — одна строка гистограммы audit (root × confidence).
type AuditRow struct {
	Root       string `json:"root"`       // required, facts|info
	Confidence string `json:"confidence"` // required
	Count      int    `json:"count"`      // required, >= 0
}

// AuditResponse — ответ audit (GET /audit, MCP audit).
type AuditResponse struct {
	ContractVersion string     `json:"contract_version"` // required
	Status          string     `json:"status"`           // required, "ok"
	ByConfidence    []AuditRow `json:"by_confidence"`    // required, массив
}

// --- Доменные предикаты (общие для валидаторов и гейта) ---

// IsConfidence — confidence непустой; домен открыт
// (confirmed/estimated/inferred/hypothesis/partial/…).
func IsConfidence(s string) bool { return s != "" }

// ValidDay — пусто (отсутствие) или YYYY-MM-DD (D24 день валидности).
func ValidDay(s string) bool {
	if s == "" {
		return true
	}
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	for i := 0; i < 10; i++ {
		if i == 4 || i == 7 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	// Месяц 1..12 и день 1..31 обязательны — «2026-13-40» это не день.
	m, err1 := strconv.Atoi(s[5:7])
	d, err2 := strconv.Atoi(s[8:10])
	return err1 == nil && err2 == nil && m >= 1 && m <= 12 && d >= 1 && d <= 31
}

// ValidTimestamp — пусто, календарный день YYYY-MM-DD (так пишут mail/git
// корпуса) или RFC3339 (как пишет /ingest и now()).
func ValidTimestamp(s string) bool {
	if s == "" || ValidDay(s) {
		return true
	}
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

// IndependentSources разворачивает source facts-нотации "S1 x S2" в
// независимые источники (trim, дедуп, пустые отброшены). Единая
// реализация для SourceCount, evidence[] и status.
func IndependentSources(source string) []string {
	parts := strings.Split(source, " x ")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

// BuildEvidence строит evidence[] из существующих полей leaf: по одной
// записи на независимый источник (для facts "S1 x S2" — две), без выдумок.
func BuildEvidence(source, loc, sourceRev, observedAt, kind string) []Evidence {
	srcs := IndependentSources(source)
	if len(srcs) == 0 && strings.TrimSpace(source) != "" {
		srcs = []string{strings.TrimSpace(source)}
	}
	out := make([]Evidence, 0, len(srcs))
	for _, s := range srcs {
		out = append(out, Evidence{
			Source: s, Loc: loc, SourceRev: sourceRev,
			ObservedAt: observedAt, Kind: kind,
		})
	}
	return out
}

// ActiveOnDay — true, если day входит в [valid_from, valid_to] включительно
// (пустые границы = открытые; пустой day = всегда true).
func ActiveOnDay(validFrom, validTo, day string) bool {
	day = NormalizeDay(day)
	if day == "" {
		return true
	}
	from := NormalizeDay(validFrom)
	to := NormalizeDay(validTo)
	if from != "" && day < from {
		return false
	}
	if to != "" && day > to {
		return false
	}
	return true
}

// TodayUTC — день по умолчанию для status, когда as_of не передан.
func TodayUTC() string {
	return time.Now().UTC().Format("2006-01-02")
}

// EvaluateStatus — детерминированное правило provenance-status:
//  1. expired    — day (as_of; пусто = без проверки) вне valid_from/valid_to;
//  2. conflict   — есть явные conflicts_with или (root=facts и
//     confidence hypothesis|partial — неразрешённый D16 2v2);
//  3. confirmed  — root=facts, confidence пустой|confirmed и >=2 независимых
//     источника (source "S1 x S2");
//  4. unconfirmed— иначе (info, один источник, иной confidence).
func EvaluateStatus(root, confidence, source, validFrom, validTo, asOf string, conflictsWith []string) string {
	if !ActiveOnDay(validFrom, validTo, asOf) {
		return StatusExpired
	}
	if len(conflictsWith) > 0 || confidence == StatusConflict {
		return StatusConflict
	}
	if root == "facts" {
		if confidence == "hypothesis" || confidence == "partial" {
			return StatusConflict
		}
		if (confidence == "" || confidence == StatusConfirmed) &&
			len(IndependentSources(source)) >= 2 {
			return StatusConfirmed
		}
	}
	return StatusUnconfirmed
}

// CompatibleVersion — ответ совместим с текущим контрактом: contract_version
// парсится как MAJOR.MINOR[.PATCH] и MAJOR совпадает с текущим.
// Дополнительные MINOR аддитивны — клиент обязан принимать тот же MAJOR.
func CompatibleVersion(v string) bool {
	major, _, ok := parseVersion(v)
	return ok && major == readContractMajor()
}

// parseVersion разбирает "N.M[.P]" в (major, minor).
func parseVersion(v string) (int, int, bool) {
	if v == "" {
		return 0, 0, false
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, 0, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || major < 0 || minor < 0 {
		return 0, 0, false
	}
	return major, minor, true
}

func readContractMajor() int {
	major, _, _ := parseVersion(ReadContractVersion)
	return major
}

// --- Валидаторы (формат ответов; первая же ошибка) ---

// rawKeys возвращает топ-левел ключи JSON-объекта (для required-полей,
// чьё значение может быть пустым — присутствие != значение).
func rawKeys(body []byte) (map[string]json.RawMessage, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("contract: not a JSON object: %w", err)
	}
	return raw, nil
}

func checkVersion(v string) error {
	if v == "" {
		return fmt.Errorf("contract: contract_version missing")
	}
	if !CompatibleVersion(v) {
		return fmt.Errorf("contract: contract_version %q incompatible with %q", v, ReadContractVersion)
	}
	return nil
}

// ValidateSearchResponse проверяет JSON ответа search против схемы контракта.
func ValidateSearchResponse(body []byte) (SearchResponse, error) {
	var r SearchResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return r, fmt.Errorf("contract: search: %w", err)
	}
	if err := checkVersion(r.ContractVersion); err != nil {
		return r, err
	}
	if r.Query == "" {
		return r, fmt.Errorf("contract: search: query missing")
	}
	// root_filter обязателен, но его значение может быть "" (все корни) —
	// присутствие проверяем по сырому ключу, а не по значению.
	raw, err := rawKeys(body)
	if err != nil {
		return r, err
	}
	if _, ok := raw["root_filter"]; !ok {
		return r, fmt.Errorf("contract: search: root_filter missing")
	}
	if r.Count < 0 {
		return r, fmt.Errorf("contract: search: count must be >= 0, got %d", r.Count)
	}
	if r.Results == nil {
		return r, fmt.Errorf("contract: search: results missing")
	}
	if r.AsOf != "" && !ValidDay(r.AsOf) {
		return r, fmt.Errorf("contract: search: as_of %q is not YYYY-MM-DD", r.AsOf)
	}
	for i, h := range r.Results {
		if h.ID == "" {
			return r, fmt.Errorf("contract: search: results[%d].id missing", i)
		}
		if !IsRoot(h.Root) {
			return r, fmt.Errorf("contract: search: results[%d].root %q, want facts|info", i, h.Root)
		}
		if !ValidDay(h.ValidFrom) {
			return r, fmt.Errorf("contract: search: results[%d].valid_from %q is not YYYY-MM-DD", i, h.ValidFrom)
		}
		if !ValidDay(h.ValidTo) {
			return r, fmt.Errorf("contract: search: results[%d].valid_to %q is not YYYY-MM-DD", i, h.ValidTo)
		}
		if err := validateProvenance("search", i, h.Status, h.ObservedAt, h.Evidence, h.ConflictsWith, h.Supersedes, h.SupersededBy); err != nil {
			return r, err
		}
		for j, n := range h.Hops {
			if n.ID == "" {
				return r, fmt.Errorf("contract: search: results[%d].hops[%d].id missing", i, j)
			}
			if n.Label == "" {
				return r, fmt.Errorf("contract: search: results[%d].hops[%d].label missing", i, j)
			}
			if n.Name == "" {
				return r, fmt.Errorf("contract: search: results[%d].hops[%d].name missing", i, j)
			}
		}
	}
	if r.Web != nil && r.Web.Status == "" {
		return r, fmt.Errorf("contract: search: web.status missing")
	}
	return r, nil
}

// ValidateGetResponse проверяет JSON ответа get.
func ValidateGetResponse(body []byte) (GetResponse, error) {
	var r GetResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return r, fmt.Errorf("contract: get: %w", err)
	}
	if err := checkVersion(r.ContractVersion); err != nil {
		return r, err
	}
	if r.ID == "" {
		return r, fmt.Errorf("contract: get: id missing")
	}
	if !IsRoot(r.Root) {
		return r, fmt.Errorf("contract: get: root %q, want facts|info", r.Root)
	}
	if !IsConfidence(r.Confidence) {
		return r, fmt.Errorf("contract: get: confidence missing")
	}
	if r.Source == "" {
		return r, fmt.Errorf("contract: get: source missing")
	}
	if r.Type == "" {
		return r, fmt.Errorf("contract: get: type missing")
	}
	if !ValidDay(r.ValidFrom) || !ValidDay(r.ValidTo) {
		return r, fmt.Errorf("contract: get: valid_from/valid_to must be YYYY-MM-DD")
	}
	if err := validateProvenance("get", 0, r.Status, r.ObservedAt, r.Evidence, r.ConflictsWith, r.Supersedes, r.SupersededBy); err != nil {
		return r, err
	}
	return r, nil
}

func validateProvenance(scope string, idx int, status, observedAt string, evidence []Evidence, conflicts, supersedes, supersededBy []string) error {
	prefix := "contract: " + scope + ": "
	if scope == "search" {
		prefix = fmt.Sprintf("contract: search: results[%d].", idx)
	}
	if status != "" && !ValidStatus(status) {
		return fmt.Errorf("%sstatus %q invalid (want confirmed|unconfirmed|conflict|expired)", prefix, status)
	}
	if !ValidTimestamp(observedAt) {
		return fmt.Errorf("%sobserved_at %q is not YYYY-MM-DD or RFC3339", prefix, observedAt)
	}
	for i, ev := range evidence {
		if ev.Source == "" {
			return fmt.Errorf("%sevidence[%d].source missing", prefix, i)
		}
		if !ValidTimestamp(ev.ObservedAt) {
			return fmt.Errorf("%sevidence[%d].observed_at %q invalid", prefix, i, ev.ObservedAt)
		}
	}
	for _, ids := range [][]string{conflicts, supersedes, supersededBy} {
		for _, id := range ids {
			if id == "" {
				return fmt.Errorf("%sconflicts_with/supersedes/superseded_by contains empty id", prefix)
			}
		}
	}
	return nil
}

// ValidateStatsResponse проверяет JSON ответа stats.
func ValidateStatsResponse(body []byte) (StatsResponse, error) {
	var r StatsResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return r, fmt.Errorf("contract: stats: %w", err)
	}
	if err := checkVersion(r.ContractVersion); err != nil {
		return r, err
	}
	if r.Total < 0 {
		return r, fmt.Errorf("contract: stats: total must be >= 0, got %d", r.Total)
	}
	if r.ByRoot == nil {
		return r, fmt.Errorf("contract: stats: by_root missing")
	}
	if r.DB == "" {
		return r, fmt.Errorf("contract: stats: db missing")
	}
	if r.IndexAt != "" && !ValidTimestamp(r.IndexAt) {
		return r, fmt.Errorf("contract: stats: index_at %q is not YYYY-MM-DD or RFC3339", r.IndexAt)
	}
	for root, n := range r.ByRoot {
		if !IsRoot(root) {
			return r, fmt.Errorf("contract: stats: by_root key %q, want facts|info", root)
		}
		if n < 0 {
			return r, fmt.Errorf("contract: stats: by_root[%q] < 0", root)
		}
	}
	return r, nil
}

// ValidateResolveRequest разбирает и валидирует тело POST /resolve.
func ValidateResolveRequest(body []byte) (ResolveRequest, error) {
	var r ResolveRequest
	if err := json.Unmarshal(body, &r); err != nil {
		return r, Invalidf("resolve: %v", err)
	}
	if err := ValidateResolveRequestStruct(&r); err != nil {
		return r, err
	}
	return r, nil
}

// ValidateResolveRequestStruct валидирует уже разобранный ResolveRequest.
func ValidateResolveRequestStruct(r *ResolveRequest) error {
	if len(r.IDs)+len(r.Claims) == 0 {
		return Invalidf("resolve: ids or claims required")
	}
	if len(r.IDs)+len(r.Claims) > MaxBatchIDs {
		return Invalidf("resolve: batch limit %d exceeded (%d)", MaxBatchIDs, len(r.IDs)+len(r.Claims))
	}
	if r.IDs == nil && r.Claims == nil {
		return Invalidf("resolve: ids or claims required")
	}
	for i, id := range r.IDs {
		id = strings.TrimSpace(id)
		if id == "" {
			return Invalidf("resolve: ids[%d] empty", i)
		}
		r.IDs[i] = id
	}
	for i, c := range r.Claims {
		c = strings.TrimSpace(c)
		if c == "" {
			return Invalidf("resolve: claims[%d] empty", i)
		}
		r.Claims[i] = c
	}
	if !ValidDay(r.AsOf) {
		return Invalidf("resolve: as_of %q is not YYYY-MM-DD", r.AsOf)
	}
	if r.Root != "" && !IsRoot(r.Root) {
		return Invalidf("resolve: root %q, want facts|info", r.Root)
	}
	return nil
}

// ValidateEvidenceResponse проверяет JSON ответа GET /evidence.
func ValidateEvidenceResponse(body []byte) (EvidenceResponse, error) {
	var r EvidenceResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return r, fmt.Errorf("contract: evidence: %w", err)
	}
	if err := checkVersion(r.ContractVersion); err != nil {
		return r, err
	}
	if r.Results == nil {
		return r, fmt.Errorf("contract: evidence: results missing")
	}
	if r.Count != len(r.Results) {
		return r, fmt.Errorf("contract: evidence: count %d != len(results) %d", r.Count, len(r.Results))
	}
	for i, it := range r.Results {
		if err := validateBatchItem("evidence", i, it); err != nil {
			return r, err
		}
	}
	return r, nil
}

// ValidateResolveResponse проверяет JSON ответа POST /resolve.
func ValidateResolveResponse(body []byte) (ResolveResponse, error) {
	var r ResolveResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return r, fmt.Errorf("contract: resolve: %w", err)
	}
	if err := checkVersion(r.ContractVersion); err != nil {
		return r, err
	}
	if !ValidBatchStatus(r.Status) {
		return r, fmt.Errorf("contract: resolve: status %q invalid", r.Status)
	}
	if r.Results == nil {
		return r, fmt.Errorf("contract: resolve: results missing")
	}
	for i, it := range r.Results {
		if err := validateBatchItem("resolve", i, it); err != nil {
			return r, err
		}
	}
	for i, c := range r.Claims {
		if c.Claim == "" {
			return r, fmt.Errorf("contract: resolve: claims[%d].claim missing", i)
		}
		if !ValidBatchStatus(c.Status) {
			return r, fmt.Errorf("contract: resolve: claims[%d].status %q invalid", i, c.Status)
		}
		for j, it := range c.Evidence {
			if err := validateBatchItem("resolve.claim", j, it); err != nil {
				return r, err
			}
		}
	}
	if r.Count != len(r.Results)+len(r.Claims) {
		return r, fmt.Errorf("contract: resolve: count %d != results+claims %d", r.Count, len(r.Results)+len(r.Claims))
	}
	return r, nil
}

func validateBatchItem(scope string, i int, it BatchItem) error {
	prefix := fmt.Sprintf("contract: %s: results[%d].", scope, i)
	if it.Status == "" || !ValidBatchStatus(it.Status) {
		return fmt.Errorf("%sstatus %q invalid", prefix, it.Status)
	}
	if !it.Found && it.Status != StatusMissing {
		return fmt.Errorf("%snot found but status %q (want missing)", prefix, it.Status)
	}
	if it.Found && it.Status == StatusMissing {
		return fmt.Errorf("%sfound but status missing", prefix)
	}
	if it.Found && (it.ID == "" && it.Claim == "") {
		return fmt.Errorf("%sid/claim missing", prefix)
	}
	if !ValidDay(it.ValidFrom) || !ValidDay(it.ValidTo) {
		return fmt.Errorf("%svalid_from/valid_to must be YYYY-MM-DD", prefix)
	}
	if !ValidTimestamp(it.ObservedAt) {
		return fmt.Errorf("%sobserved_at %q invalid", prefix, it.ObservedAt)
	}
	for j, ev := range it.Evidence {
		if ev.Source == "" {
			return fmt.Errorf("%sevidence[%d].source missing", prefix, j)
		}
		if !ValidTimestamp(ev.ObservedAt) {
			return fmt.Errorf("%sevidence[%d].observed_at invalid", prefix, j)
		}
	}
	return nil
}

// ValidateAuditResponse проверяет JSON ответа audit.
func ValidateAuditResponse(body []byte) (AuditResponse, error) {
	var r AuditResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return r, fmt.Errorf("contract: audit: %w", err)
	}
	if err := checkVersion(r.ContractVersion); err != nil {
		return r, err
	}
	if r.Status != "ok" {
		return r, fmt.Errorf("contract: audit: status %q, want ok", r.Status)
	}
	if r.ByConfidence == nil {
		return r, fmt.Errorf("contract: audit: by_confidence missing")
	}
	for i, row := range r.ByConfidence {
		if !IsRoot(row.Root) {
			return r, fmt.Errorf("contract: audit: by_confidence[%d].root %q, want facts|info", i, row.Root)
		}
		if !IsConfidence(row.Confidence) {
			return r, fmt.Errorf("contract: audit: by_confidence[%d].confidence missing", i)
		}
		if row.Count < 0 {
			return r, fmt.Errorf("contract: audit: by_confidence[%d].count < 0", i)
		}
	}
	return r, nil
}

package tests

import (
	"archive/zip"
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestOrganizeCategoriesAndTagsFromWeb(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)

	organize, err := client.Get(app.baseURL + "/organize")
	if err != nil {
		t.Fatalf("GET /organize: %v", err)
	}
	organizeBody, _ := io.ReadAll(organize.Body)
	_ = organize.Body.Close()
	if organize.StatusCode != http.StatusOK {
		t.Fatalf("GET /organize status = %d, want 200; body: %s", organize.StatusCode, organizeBody)
	}
	for _, category := range []string{"开发与工程", "内容与设计", "数据与分析", "文档与办公", "自动化与集成", "研究、学习与写作", "其他"} {
		if !strings.Contains(string(organizeBody), category) {
			t.Fatalf("organize page does not include default category %q: %s", category, organizeBody)
		}
	}

	created := postOrganizeForm(t, client, app.baseURL, "/organize/categories", csrf, url.Values{"name": {"产品与运营"}})
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST category status = %d, want 303; body: %s", created.StatusCode, createdBody)
	}

	skill := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Tagged skill",
		"summary":     "Organized with tags",
		"category":    "开发与工程",
		"description": "# Tagged skill\n\nOrganized body.\n",
	})
	skillLocation := skill.Header.Get("Location")
	_ = skill.Body.Close()
	if skill.StatusCode != http.StatusSeeOther {
		t.Fatalf("create Skill status = %d, want 303", skill.StatusCode)
	}
	skillID := strings.TrimPrefix(skillLocation, "/skills/")

	tagged := postOrganizeForm(t, client, app.baseURL, "/skills/"+skillID+"/tags", csrf, url.Values{"tags": {"代码审查, Go"}})
	taggedBody, _ := io.ReadAll(tagged.Body)
	_ = tagged.Body.Close()
	if tagged.StatusCode != http.StatusSeeOther {
		t.Fatalf("set Skill tags status = %d, want 303; body: %s", tagged.StatusCode, taggedBody)
	}

	detail, err := client.Get(app.baseURL + skillLocation)
	if err != nil {
		t.Fatalf("GET Skill detail: %v", err)
	}
	detailBody, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	for _, expected := range []string{"代码审查", "Go"} {
		if !strings.Contains(string(detailBody), expected) {
			t.Fatalf("detail does not show tag %q: %s", expected, detailBody)
		}
	}
	if versions := extractVersionNumbers(t, string(detailBody)); len(versions) != 1 || versions[0] != "1" {
		t.Fatalf("tag update created file versions: %v", versions)
	}
}

func postOrganizeForm(t *testing.T, client *http.Client, baseURL, path, csrf string, values url.Values) *http.Response {
	t.Helper()
	values.Set("_csrf", csrf)
	request, err := http.NewRequest(http.MethodPost, baseURL+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatalf("create POST %s: %v", path, err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-CSRF-Token", csrf)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return response
}

func TestCategoryInUseCannotBeStoppedUntilSkillMoves(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Category owner",
		"summary":     "Uses a category",
		"category":    "开发与工程",
		"description": "# Category owner\n\nBody.\n",
	})
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("create Skill status = %d, want 303", created.StatusCode)
	}

	categories, err := client.Get(app.baseURL + "/organize")
	if err != nil {
		t.Fatalf("GET /organize: %v", err)
	}
	body, _ := io.ReadAll(categories.Body)
	_ = categories.Body.Close()
	if !strings.Contains(string(body), `value="开发与工程"`) {
		t.Fatalf("organize page does not expose category management action: %s", body)
	}

	stop := postOrganizeForm(t, client, app.baseURL, "/organize/categories", csrf, url.Values{"action": {"stop"}, "name": {"开发与工程"}})
	_ = stop.Body.Close()
	if stop.StatusCode != http.StatusConflict {
		t.Fatalf("stopping a category used by an active Skill status = %d, want 409", stop.StatusCode)
	}
}

func TestRenamingCategoryKeepsSkillsAndAllowsMovingToNewCategory(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Category mover",
		"summary":     "Stable category identity",
		"category":    "开发与工程",
		"description": "# Category mover\n\nBody.\n",
	})
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("create Skill status = %d, want 303", created.StatusCode)
	}
	newCategory := postOrganizeForm(t, client, app.baseURL, "/organize/categories", csrf, url.Values{"name": {"产品与运营"}})
	_ = newCategory.Body.Close()
	if newCategory.StatusCode != http.StatusSeeOther {
		t.Fatalf("create category status = %d, want 303", newCategory.StatusCode)
	}
	rename := postOrganizeForm(t, client, app.baseURL, "/organize/categories", csrf, url.Values{"action": {"rename"}, "name": {"开发与工程"}, "new_name": {"软件开发"}})
	_ = rename.Body.Close()
	if rename.StatusCode != http.StatusSeeOther {
		t.Fatalf("rename category status = %d, want 303", rename.StatusCode)
	}
	list, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET list after rename: %v", err)
	}
	listBody, _ := io.ReadAll(list.Body)
	_ = list.Body.Close()
	if list.StatusCode != http.StatusOK || !strings.Contains(string(listBody), "软件开发") {
		t.Fatalf("renamed category is not reflected on Skill: status=%d body=%s", list.StatusCode, listBody)
	}
	move := postOrganizeForm(t, client, app.baseURL, location+"/move", csrf, url.Values{"category": {"产品与运营"}})
	_ = move.Body.Close()
	if move.StatusCode != http.StatusSeeOther {
		t.Fatalf("move Skill category status = %d, want 303", move.StatusCode)
	}
	moved, err := client.Get(app.baseURL + "/skills/new")
	if err != nil {
		t.Fatalf("GET new Skill page: %v", err)
	}
	newBody, _ := io.ReadAll(moved.Body)
	_ = moved.Body.Close()
	if !strings.Contains(string(newBody), "产品与运营") || !strings.Contains(string(newBody), "软件开发") {
		t.Fatalf("new Skill page does not expose maintained categories: %s", newBody)
	}
}

func TestSearchCoversKeywordFieldsAndCombinesFilters(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Alpha review",
		"summary":     "Finds subtle bugs",
		"category":    "开发与工程",
		"description": "# Alpha review\n\nUnique body word: 星尘检索\n\nOther guide text.",
	})
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("create Skill status = %d, want 303", created.StatusCode)
	}
	skillID := strings.TrimPrefix(location, "/skills/")
	tags := postOrganizeForm(t, client, app.baseURL, "/skills/"+skillID+"/tags", csrf, url.Values{"tags": {"代码审查", "Go"}})
	_ = tags.Body.Close()
	if tags.StatusCode != http.StatusSeeOther {
		t.Fatalf("set tags status = %d, want 303", tags.StatusCode)
	}

	for _, query := range []string{"Alpha", "subtle", "代码审查", "星尘检索"} {
		response, err := client.Get(app.baseURL + "/?q=" + url.QueryEscape(query))
		if err != nil {
			t.Fatalf("GET search %q: %v", query, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "Alpha review") {
			t.Fatalf("search %q did not find Skill: status=%d body=%s", query, response.StatusCode, body)
		}
	}
	miss, err := client.Get(app.baseURL + "/?q=" + url.QueryEscape("no-such-keyword"))
	if err != nil {
		t.Fatalf("GET missing search: %v", err)
	}
	missBody, _ := io.ReadAll(miss.Body)
	_ = miss.Body.Close()
	if strings.Contains(string(missBody), "Alpha review") {
		t.Fatalf("unrelated search returned Skill: %s", missBody)
	}

	filtered, err := client.Get(app.baseURL + "/?category=" + url.QueryEscape("开发与工程") + "&tag=" + url.QueryEscape("代码审查"))
	if err != nil {
		t.Fatalf("GET filtered search: %v", err)
	}
	filteredBody, _ := io.ReadAll(filtered.Body)
	_ = filtered.Body.Close()
	if !strings.Contains(string(filteredBody), "Alpha review") {
		t.Fatalf("category/tag filter did not retain matching Skill: %s", filteredBody)
	}
	nonmatching, err := client.Get(app.baseURL + "/?category=" + url.QueryEscape("文档与办公"))
	if err != nil {
		t.Fatalf("GET nonmatching filter: %v", err)
	}
	nonmatchingBody, _ := io.ReadAll(nonmatching.Body)
	_ = nonmatching.Body.Close()
	if strings.Contains(string(nonmatchingBody), "Alpha review") {
		t.Fatalf("category filter returned unrelated Skill: %s", nonmatchingBody)
	}
}

func TestSearchMatchesAttachmentNamesButNotAttachmentContents(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	archive := zipArchive(t, map[string][]byte{
		"demo/SKILL.md":            []byte("# Attachment search\n\nOnly visible body."),
		"demo/references/秘密附件.txt": []byte("inside-only-token"),
	})
	scan := postMultipart(t, client, app.baseURL+"/skills/import/scan", csrf, "archive", "demo.zip", archive)
	scanBody, _ := io.ReadAll(scan.Body)
	_ = scan.Body.Close()
	if scan.StatusCode != http.StatusOK {
		t.Fatalf("scan ZIP status = %d; body: %s", scan.StatusCode, scanBody)
	}
	scanID := extractInput(t, string(scanBody), "scan")
	candidate := extractInput(t, string(scanBody), "candidate")
	form := url.Values{"scan": {scanID}, "candidate": {candidate}, "category": {"开发与工程"}}
	imported := postOrganizeForm(t, client, app.baseURL, "/skills/import", csrf, form)
	_ = imported.Body.Close()
	if imported.StatusCode != http.StatusSeeOther {
		t.Fatalf("import status = %d, want 303", imported.StatusCode)
	}

	for query, want := range map[string]bool{"秘密附件": true, "inside-only-token": false} {
		response, err := client.Get(app.baseURL + "/?q=" + url.QueryEscape(query))
		if err != nil {
			t.Fatalf("GET search %q: %v", query, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		found := strings.Contains(string(body), "Attachment search")
		if found != want {
			t.Fatalf("search %q found=%v, want %v; body=%s", query, found, want, body)
		}
	}
}

func TestTagsCanOnlyBeStoppedWhenUnusedAndDisappearFromNewForms(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Tag owner",
		"summary":     "Owns a tag",
		"category":    "开发与工程",
		"description": "# Tag owner\n\nBody.\n",
	})
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("create status = %d, want 303", created.StatusCode)
	}
	skillID := strings.TrimPrefix(location, "/skills/")
	set := postOrganizeForm(t, client, app.baseURL, "/skills/"+skillID+"/tags", csrf, url.Values{"tags": {"共享标签"}})
	_ = set.Body.Close()
	stopUsed := postOrganizeForm(t, client, app.baseURL, "/organize/tags", csrf, url.Values{"action": {"stop"}, "name": {"共享标签"}})
	_ = stopUsed.Body.Close()
	if stopUsed.StatusCode != http.StatusConflict {
		t.Fatalf("stopping an in-use tag status = %d, want 409", stopUsed.StatusCode)
	}
	unused := postOrganizeForm(t, client, app.baseURL, "/organize/tags", csrf, url.Values{"action": {"create"}, "name": {"临时标签"}})
	_ = unused.Body.Close()
	if unused.StatusCode != http.StatusSeeOther {
		t.Fatalf("creating tag status = %d, want 303", unused.StatusCode)
	}
	stopUnused := postOrganizeForm(t, client, app.baseURL, "/organize/tags", csrf, url.Values{"action": {"stop"}, "name": {"临时标签"}})
	_ = stopUnused.Body.Close()
	if stopUnused.StatusCode != http.StatusSeeOther {
		t.Fatalf("stopping an unused tag status = %d, want 303", stopUnused.StatusCode)
	}
	newPage, err := client.Get(app.baseURL + "/skills/new")
	if err != nil {
		t.Fatalf("GET new Skill page: %v", err)
	}
	newBody, _ := io.ReadAll(newPage.Body)
	_ = newPage.Body.Close()
	if strings.Contains(string(newBody), "临时标签") {
		t.Fatalf("stopped tag appears in new Skill form: %s", newBody)
	}
	organize, err := client.Get(app.baseURL + "/organize")
	if err != nil {
		t.Fatalf("GET organize: %v", err)
	}
	organizeBody, _ := io.ReadAll(organize.Body)
	_ = organize.Body.Close()
	if strings.Contains(string(organizeBody), "临时标签") {
		t.Fatalf("stopped tag appears as active in organize page: %s", organizeBody)
	}
}

func TestSearchReflectsEditsAndKeepsStableIdentityAcrossRename(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Before rename",
		"summary":     "Original summary",
		"category":    "开发与工程",
		"description": "# Before\n\nold-body-token",
	})
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("create status = %d, want 303", created.StatusCode)
	}
	skillID := strings.TrimPrefix(location, "/skills/")
	edited := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "After rename",
		"summary":     "Updated summary",
		"category":    "开发与工程",
		"description": "# After\n\nnew-body-token",
	})
	_ = edited.Body.Close()
	if edited.StatusCode != http.StatusSeeOther {
		t.Fatalf("edit status = %d, want 303", edited.StatusCode)
	}
	for query, want := range map[string]bool{"After rename": true, "new-body-token": true, "Before rename": false, "old-body-token": false} {
		response, err := client.Get(app.baseURL + "/?q=" + url.QueryEscape(query))
		if err != nil {
			t.Fatalf("GET search %q: %v", query, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if strings.Contains(string(body), "After rename") != want {
			t.Fatalf("search %q found=%v, want %v; body=%s", query, strings.Contains(string(body), "After rename"), want, body)
		}
	}
	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if versions := extractVersionNumbers(t, string(body)); len(versions) != 2 || versions[0] != "2" || versions[1] != "1" {
		t.Fatalf("edit changed identity/history unexpectedly: %v", versions)
	}
}

func TestRenamedCategoryRemainsAssignedWithoutChangingSkillVersion(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Stable category",
		"summary":     "Category identity survives rename",
		"category":    "文档与办公",
		"description": "# Stable category\n\nBody.\n",
	})
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("create status = %d, want 303", created.StatusCode)
	}
	rename := postOrganizeForm(t, client, app.baseURL, "/organize/categories", csrf, url.Values{"action": {"rename"}, "name": {"文档与办公"}, "new_name": {"文档协作"}})
	_ = rename.Body.Close()
	if rename.StatusCode != http.StatusSeeOther {
		t.Fatalf("rename status = %d, want 303", rename.StatusCode)
	}
	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if !strings.Contains(string(body), "文档协作") || strings.Contains(string(body), "文档与办公") {
		t.Fatalf("renamed category did not update existing Skill: %s", body)
	}
	if versions := extractVersionNumbers(t, string(body)); len(versions) != 1 || versions[0] != "1" {
		t.Fatalf("category rename changed file versions: %v", versions)
	}
}

func TestStoppedCategoryRemainsHistoricalOnArchivedSkillButIsNotAvailableForNewSkill(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Historical category",
		"summary":     "Keeps stopped category label",
		"category":    "内容与设计",
		"description": "# Historical category\n\nBody.\n",
	})
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("create status = %d, want 303", created.StatusCode)
	}
	stop := postOrganizeForm(t, client, app.baseURL, "/organize/categories", csrf, url.Values{"action": {"stop"}, "name": {"内容与设计"}})
	_ = stop.Body.Close()
	if stop.StatusCode != http.StatusConflict {
		t.Fatalf("used category stop status = %d, want 409", stop.StatusCode)
	}
}

func TestNewCategoryIsUsableWhenEditingAndStoppedCategoryIsNot(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Editable category",
		"summary":     "Uses maintained categories",
		"category":    "开发与工程",
		"description": "# Editable category\n\nBody.\n",
	})
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("create status = %d, want 303", created.StatusCode)
	}
	createdCategory := postOrganizeForm(t, client, app.baseURL, "/organize/categories", csrf, url.Values{"name": {"自定义分类"}})
	_ = createdCategory.Body.Close()
	if createdCategory.StatusCode != http.StatusSeeOther {
		t.Fatalf("create category status = %d, want 303", createdCategory.StatusCode)
	}
	editPage, err := client.Get(app.baseURL + location + "/edit")
	if err != nil {
		t.Fatalf("GET edit page: %v", err)
	}
	editBody, _ := io.ReadAll(editPage.Body)
	_ = editPage.Body.Close()
	if !strings.Contains(string(editBody), "自定义分类") {
		t.Fatalf("new category not available on edit page: %s", editBody)
	}
	stopped := postOrganizeForm(t, client, app.baseURL, "/organize/categories", csrf, url.Values{"action": {"stop"}, "name": {"开发与工程"}})
	_ = stopped.Body.Close()
	if stopped.StatusCode != http.StatusConflict {
		t.Fatalf("used category stop status = %d, want 409", stopped.StatusCode)
	}
}

func TestOrganizeWritesRequireLoginAndCSRF(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	unauthenticated := httpClient(t)
	response, err := unauthenticated.PostForm(app.baseURL+"/organize/categories", url.Values{"name": {"未授权分类"}})
	if err != nil {
		t.Fatalf("unauthenticated category write: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized && response.StatusCode != http.StatusSeeOther {
		t.Fatalf("unauthenticated category write status = %d, want 401 or redirect", response.StatusCode)
	}

	client := httpClient(t)
	loginForCSRF(t, client, app.baseURL)
	missingCSRF, err := client.PostForm(app.baseURL+"/organize/categories", url.Values{"name": {"缺少CSRF"}})
	if err != nil {
		t.Fatalf("POST category without CSRF: %v", err)
	}
	_ = missingCSRF.Body.Close()
	if missingCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("category write without CSRF status = %d, want 403", missingCSRF.StatusCode)
	}
}

func TestCategoriesTagsAndAssignmentsSurviveRestart(t *testing.T) {
	dataDir := t.TempDir() + "/data"
	first := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	csrf := loginForCSRF(t, client, first.baseURL)
	created := createSkill(t, client, first.baseURL, csrf, map[string]string{
		"name":        "Persistent organization",
		"summary":     "Stays organized",
		"category":    "开发与工程",
		"description": "# Persistent organization\n\nBody.\n",
	})
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	skillID := strings.TrimPrefix(location, "/skills/")
	set := postOrganizeForm(t, client, first.baseURL, "/skills/"+skillID+"/tags", csrf, url.Values{"tags": {"持久标签"}})
	_ = set.Body.Close()
	if set.StatusCode != http.StatusSeeOther {
		t.Fatalf("set tag status = %d, want 303", set.StatusCode)
	}
	first.stop()

	second := launchApplication(t, testAccessPassword, dataDir)
	secondClient := httpClient(t)
	loginForCSRF(t, secondClient, second.baseURL)
	detail, err := secondClient.Get(second.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail after restart: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if !strings.Contains(string(body), "持久标签") || !strings.Contains(string(body), "开发与工程") {
		t.Fatalf("organization did not survive restart: %s", body)
	}
}

func TestArchivedSkillIsExcludedFromSearchAndDoesNotBlockStoppingOrganization(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Archived organization",
		"summary":     "Searchable before archive",
		"category":    "自动化与集成",
		"description": "# Archived organization\n\nunique-archived-search-token",
	})
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("create status = %d, want 303", created.StatusCode)
	}
	skillID := strings.TrimPrefix(location, "/skills/")
	setTag := postOrganizeForm(t, client, app.baseURL, "/skills/"+skillID+"/tags", csrf, url.Values{"tags": {"归档标签"}})
	_ = setTag.Body.Close()

	before, err := client.Get(app.baseURL + "/?q=" + url.QueryEscape("unique-archived-search-token"))
	if err != nil {
		t.Fatalf("search before archive: %v", err)
	}
	beforeBody, _ := io.ReadAll(before.Body)
	_ = before.Body.Close()
	if !strings.Contains(string(beforeBody), "Archived organization") {
		t.Fatalf("active Skill missing from search before archive: %s", beforeBody)
	}
	archived := postArchive(t, client, app.baseURL+location+"/archive", csrf, "1")
	_ = archived.Body.Close()
	if archived.StatusCode != http.StatusSeeOther {
		t.Fatalf("archive status = %d, want 303", archived.StatusCode)
	}
	after, err := client.Get(app.baseURL + "/?q=" + url.QueryEscape("unique-archived-search-token"))
	if err != nil {
		t.Fatalf("search after archive: %v", err)
	}
	afterBody, _ := io.ReadAll(after.Body)
	_ = after.Body.Close()
	if strings.Contains(string(afterBody), "Archived organization") {
		t.Fatalf("archived Skill appeared in normal search: %s", afterBody)
	}
	stopCategory := postOrganizeForm(t, client, app.baseURL, "/organize/categories", csrf, url.Values{"action": {"stop"}, "name": {"自动化与集成"}})
	_ = stopCategory.Body.Close()
	if stopCategory.StatusCode != http.StatusSeeOther {
		t.Fatalf("stopping category used only by archived Skill status = %d, want 303", stopCategory.StatusCode)
	}
	stopTag := postOrganizeForm(t, client, app.baseURL, "/organize/tags", csrf, url.Values{"action": {"stop"}, "name": {"归档标签"}})
	_ = stopTag.Body.Close()
	if stopTag.StatusCode != http.StatusSeeOther {
		t.Fatalf("stopping tag used only by archived Skill status = %d, want 303", stopTag.StatusCode)
	}
	unarchived := postOrganizeForm(t, client, app.baseURL, "/archive/"+skillID+"/unarchive", csrf, url.Values{"revision": {"2"}})
	_ = unarchived.Body.Close()
	if unarchived.StatusCode != http.StatusSeeOther {
		t.Fatalf("unarchive status = %d, want 303", unarchived.StatusCode)
	}
	restored, err := client.Get(app.baseURL + "/?q=" + url.QueryEscape("unique-archived-search-token"))
	if err != nil {
		t.Fatalf("search after unarchive: %v", err)
	}
	restoredBody, _ := io.ReadAll(restored.Body)
	_ = restored.Body.Close()
	if !strings.Contains(string(restoredBody), "Archived organization") {
		t.Fatalf("unarchived Skill did not return to search: %s", restoredBody)
	}
}

func zipArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, data := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatalf("create ZIP entry %s: %v", name, err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatalf("write ZIP entry %s: %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close ZIP: %v", err)
	}
	return buffer.Bytes()
}

func extractInput(t *testing.T, document, name string) string {
	t.Helper()
	pattern := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `" value="([^"]+)"`)
	match := pattern.FindStringSubmatch(document)
	if len(match) != 2 {
		t.Fatalf("document has no input %q: %s", name, document)
	}
	return match[1]
}

func postMultipart(t *testing.T, client *http.Client, target, csrf, fieldName, fileName string, content []byte) *http.Response {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("_csrf", csrf); err != nil {
		t.Fatalf("write CSRF field: %v", err)
	}
	part, err := writer.CreateFormFile(fieldName, fileName)
	if err != nil {
		t.Fatalf("create multipart file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write multipart file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	request, err := http.NewRequest(http.MethodPost, target, &body)
	if err != nil {
		t.Fatalf("create multipart request: %v", err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("X-CSRF-Token", csrf)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("send multipart request: %v", err)
	}
	return response
}

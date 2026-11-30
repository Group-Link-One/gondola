package api

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"deploy-api/internal/domain"
	"deploy-api/internal/store"
)

func TestDeleteBuild(t *testing.T) {
	env := setupAuthTestServer(t)
	defer env.cleanup()

	builds := store.NewBuildStore(env.db)
	insert := func(tag string, prev *int64) int64 {
		id, err := builds.Create(&domain.Build{AppName: "del-app", SourceRepo: "app-test", ImageTag: tag,
			ImageURI: "r/x:" + tag, CommitSHA: "sha-" + tag, Branch: "main", BuiltAt: time.Now(),
			AnalysisStatus: "pending", PreviousBuildID: prev})
		if err != nil {
			t.Fatalf("insert build: %v", err)
		}
		return id
	}
	deploy := func(envName string, build int64, prev *int64, at time.Time) int64 {
		res, err := env.db.Exec(`INSERT INTO deployments (environment, build_id, previous_build_id, deployed_at, status) VALUES (?, ?, ?, ?, 'pushed')`,
			envName, build, prev, at)
		if err != nil {
			t.Fatalf("seed deployment: %v", err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	now := time.Now()

	live := insert("v1", nil)
	junk := insert("v2", &live)
	child := insert("v3", &junk)
	oldProd := insert("v4", nil)
	freshProd := insert("v5", nil)

	deploy("staging", live, nil, now.Add(-3*time.Hour))
	junkDep := deploy("staging", junk, &live, now.Add(-2*time.Hour))
	afterJunk := deploy("staging", live, &junk, now.Add(-time.Hour))
	deploy("prod", oldProd, nil, now.Add(-48*time.Hour))
	deploy("prod", live, &oldProd, now.Add(-47*time.Hour))
	deploy("prod", freshProd, &live, now.Add(-2*time.Hour))
	deploy("prod", live, &freshProd, now.Add(-time.Hour))

	if _, err := env.db.Exec(`INSERT INTO memory_suggestions (repo_id, build_id, action, content) VALUES ('app-test', ?, 'add', 'x')`, junk); err != nil {
		t.Fatalf("seed suggestion: %v", err)
	}

	path := func(id int64) string { return "/api/v1/admin/builds/" + strconv.FormatInt(id, 10) }

	_, deployerToken := seedUser(t, env, "dep", "passw0rd123", domain.RoleDeployer)
	if rr, _ := doJSON(t, env.router, "DELETE", path(junk), deployerToken, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for deployer, got %d", rr.Code)
	}

	_, adminToken := seedUser(t, env, "adm", "passw0rd123", domain.RoleAdmin)
	for name, id := range map[string]int64{"live build": live, "prod deploy older than 24h": oldProd} {
		if rr, _ := doJSON(t, env.router, "DELETE", path(id), adminToken, nil); rr.Code != http.StatusConflict {
			t.Fatalf("%s: expected 409, got %d: %s", name, rr.Code, rr.Body.String())
		}
	}
	for name, id := range map[string]int64{"staging-only": junk, "prod within 24h": freshProd} {
		if rr, _ := doJSON(t, env.router, "DELETE", path(id), adminToken, nil); rr.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", name, rr.Code, rr.Body.String())
		}
	}
	if rr, _ := doJSON(t, env.router, "DELETE", path(junk), adminToken, nil); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on second delete, got %d", rr.Code)
	}

	var gone int
	env.db.QueryRow(`SELECT COUNT(*) FROM deployments WHERE id = ? OR build_id IN (?, ?)`, junkDep, junk, freshProd).Scan(&gone)
	if gone != 0 {
		t.Fatalf("expected deployments of deleted builds removed, %d left", gone)
	}
	var depPrev, buildPrev int64
	var suggBuild any
	env.db.QueryRow(`SELECT previous_build_id FROM deployments WHERE id = ?`, afterJunk).Scan(&depPrev)
	env.db.QueryRow(`SELECT previous_build_id FROM builds WHERE id = ?`, child).Scan(&buildPrev)
	env.db.QueryRow(`SELECT build_id FROM memory_suggestions`).Scan(&suggBuild)
	if depPrev != live || buildPrev != live || suggBuild != nil {
		t.Fatalf("references not repointed: deployment prev=%d build prev=%d suggestion=%v", depPrev, buildPrev, suggBuild)
	}
	var prodPrev int64
	env.db.QueryRow(`SELECT previous_build_id FROM deployments WHERE environment = 'prod' AND build_id = ? ORDER BY deployed_at DESC LIMIT 1`, live).Scan(&prodPrev)
	if prodPrev != live {
		t.Fatalf("prod deployment prev should fall back to %d, got %d", live, prodPrev)
	}
}

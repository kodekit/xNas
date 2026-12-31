package core

import (
	"net/http"
)

func (c *Core) routes() http.Handler {
	m := http.NewServeMux()
	// Open endpoints. Each one does its own checking.
	m.HandleFunc("GET /api/session", c.session)
	m.HandleFunc("POST /api/login", c.login)
	m.HandleFunc("POST /api/logout", c.logout)
	m.HandleFunc("POST /api/setup", c.setup)

	// Everything below requires a session.
	h := func(p string, f handler) { m.HandleFunc(p, c.api(f)) }
	h("POST /api/password", in(c.changePassword))
	h("GET /api/overview", c.overview)
	h("GET /api/pulse", c.pulse)
	h("GET /api/network", c.network)
	h("PUT /api/network/{name}", in(c.setNetwork))
	h("POST /api/network/keep", c.keepNetwork)
	h("POST /api/network/undo", c.cancelNetwork)
	h("GET /api/logs", c.logs)
	h("POST /api/services/{unit}/{action}", c.serviceAction)
	h("POST /api/power/{action}", c.power)

	h("GET /api/jobs", func(*http.Request) (any, error) { return c.jobs.all(), nil })
	h("GET /api/jobs/{id}", func(r *http.Request) (any, error) {
		if j := c.jobs.get(r.PathValue("id")); j != nil {
			return j, nil
		}
		return nil, errNotFound
	})
	h("POST /api/jobs/{id}/stop", func(r *http.Request) (any, error) { return nil, c.jobs.stop(r.PathValue("id")) })

	h("GET /api/disks", c.listDisks)
	h("POST /api/disks/format", in(c.formatDisk))
	h("POST /api/disks/adopt", in(c.adoptDisk))
	h("POST /api/disks/{id}/detach", c.detachDisk)
	h("POST /api/disks/{id}/attach", c.attachDisk)
	h("POST /api/disks/{id}/accept", c.acceptDisk)
	h("POST /api/disks/{id}/role", in(c.roleDisk))
	h("DELETE /api/disks/{id}", c.forgetDisk)
	h("GET /api/storage/{id}/folders", c.diskFolders)

	h("GET /api/pools", c.listPools)
	h("POST /api/pools", in(c.addPool))
	h("POST /api/pools/{id}/grow", in(c.growPool))
	h("POST /api/pools/{id}/detach", c.detachPool)
	h("POST /api/pools/{id}/attach", c.attachPool)
	h("DELETE /api/pools/{id}", c.removePool)
	h("POST /api/arrays/{id}/run", in(c.runArray))
	h("PUT /api/arrays/{id}", in(c.editArray))

	h("GET /api/shares", c.listShares)
	h("POST /api/shares", in(c.saveShare))
	h("PUT /api/shares/{id}", in(c.saveShare))
	h("DELETE /api/shares/{id}", c.deleteShare)
	h("POST /api/shares/{id}/permissions", c.fixPerms)
	h("GET /api/bin/{id}", c.listBin)
	h("POST /api/bin/{id}/restore", in(c.restoreBin))
	h("POST /api/bin/{id}/purge", in(c.purgeBin))

	h("GET /api/users", c.listUsers)
	h("POST /api/users", in(c.addUser))
	h("PUT /api/users/{name}", in(c.editUser))
	h("DELETE /api/users/{name}", c.deleteUser)

	h("GET /api/files", c.listFiles)
	m.HandleFunc("GET /api/files/content", c.raw(c.download))
	h("PUT /api/files/content", c.upload)
	h("POST /api/files/mkdir", in(c.mkdir))
	h("POST /api/files/rename", in(c.rename))
	h("POST /api/files/delete", in(c.deleteFiles))
	h("POST /api/files/move", in(c.moveFiles))
	h("POST /api/files/copy", in(c.copyFiles))

	h("GET /api/tasks", c.listTasks)
	h("POST /api/tasks", in(c.saveTask))
	h("PUT /api/tasks/{id}", in(c.saveTask))
	h("DELETE /api/tasks/{id}", c.deleteTask)
	h("POST /api/tasks/{id}/run", in(c.runTask))
	h("PUT /api/rclone", in(c.saveRclone))
	h("POST /api/sshkey", c.makeKey)

	h("GET /api/docker", c.dockerOverview)
	h("GET /api/docker/stats", c.dockerStats)
	h("POST /api/docker/containers", in(c.createContainer))
	h("POST /api/docker/containers/{id}/{action}", c.containerAction)
	h("DELETE /api/docker/containers/{id}", c.containerRemove)
	h("GET /api/docker/containers/{id}/logs", c.containerLogs)
	h("POST /api/docker/pull", in(c.pull))
	h("POST /api/docker/prune", c.pruneImages)
	h("POST /api/docker/new/{kind}", in(c.dockerCreate))
	h("DELETE /api/docker/{kind}/{id}", c.dockerDelete)
	h("GET /api/docker/stacks/{name}", c.getStack)
	h("PUT /api/docker/stacks/{name}", in(c.saveStack))
	h("POST /api/docker/stacks/{name}/{action}", c.stackAction)

	h("GET /api/settings", c.settings)
	h("PUT /api/settings", in(c.saveSettings))
	h("POST /api/settings/drift", c.resetDrift)
	h("POST /api/backup", c.backupNow)
	h("POST /api/backup/restore", in(c.restoreBackup))
	m.HandleFunc("GET /api/backup/{name}", c.raw(c.backupDownload))

	// Local root only, verified through the socket's peer credentials.
	root := func(p string, f handler) {
		m.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			if uid, ok := r.Context().Value(peerKey{}).(int); !ok || uid != 0 || r.Header.Get("X-Forwarded-For") != "" {
				writeErr(w, &apiErr{http.StatusForbidden, "local root only"})
				return
			}
			v, err := f(r)
			audit("root", "", r.Method+" "+r.URL.Path, err)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, 200, v)
		})
	}
	root("POST /local/run/{what}", func(r *http.Request) (any, error) { return c.runScheduled(r.PathValue("what")) })
	root("POST /local/password", in(func(r *http.Request, v credentials) (any, error) {
		return nil, c.setAdminPassword(v.Name, v.Password)
	}))
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { writeErr(w, errNotFound) })
	return m
}

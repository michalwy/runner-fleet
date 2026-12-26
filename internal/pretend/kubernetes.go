package pretend

import (
	"maps"
	"net/http"
	"strconv"
)

// Kubernetes pretends to be the part of its API that keeps ConfigMaps, for the namespace ci.
type Kubernetes struct {
	// NoCreate refuses new ConfigMaps, as the smallest set of permissions does.
	NoCreate bool

	state
	last int
	maps map[string]map[string]any
}

// Token is what the caller must send.
const Token = "kubernetes"

// NewKubernetes returns one without ConfigMaps.
func NewKubernetes() *Kubernetes { return &Kubernetes{maps: map[string]map[string]any{}} }

// Put writes a ConfigMap as somebody else would do it.
func (k *Kubernetes) Put(name string, labels, data map[string]string) {
	k.Lock()
	defer k.Unlock()
	k.store(name, map[string]any{"metadata": map[string]any{"name": name, "labels": labels}, "data": data})
}

// Get returns a ConfigMap, or nil.
func (k *Kubernetes) Get(name string) map[string]any {
	k.Lock()
	defer k.Unlock()
	return maps.Clone(k.maps[name])
}

func (k *Kubernetes) store(name string, o map[string]any) {
	k.last++
	o["metadata"].(map[string]any)["resourceVersion"] = strconv.Itoa(k.last)
	k.maps[name] = o
}

// Handler serves the API.
func (k *Kubernetes) Handler() http.Handler {
	mux := http.NewServeMux()
	const path = "/api/v1/namespaces/ci/configmaps"
	answer := func(pattern string, f func(r *http.Request) (int, any)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			k.Lock()
			defer k.Unlock()
			if r.Header.Get("Authorization") != "Bearer "+Token {
				respond(w, http.StatusUnauthorized, map[string]any{"message": "Unauthorized"})
				return
			}
			status, body := f(r)
			respond(w, status, body)
		})
	}
	refuse := func(status int, message string) (int, any) {
		return status, map[string]any{"kind": "Status", "message": message}
	}
	answer("GET "+path+"/{name}", func(r *http.Request) (int, any) {
		if o := k.maps[r.PathValue("name")]; o != nil {
			return 200, o
		}
		return refuse(404, "not found")
	})
	answer("POST "+path, func(r *http.Request) (int, any) {
		o := read[map[string]any](r)
		name := o["metadata"].(map[string]any)["name"].(string)
		switch {
		case k.NoCreate:
			return refuse(403, "forbidden")
		case k.maps[name] != nil:
			return refuse(409, "already exists")
		}
		k.store(name, o)
		return 201, o
	})
	answer("PUT "+path+"/{name}", func(r *http.Request) (int, any) {
		o, old := read[map[string]any](r), k.maps[r.PathValue("name")]
		if old == nil {
			return refuse(404, "not found")
		}
		if o["metadata"].(map[string]any)["resourceVersion"] != old["metadata"].(map[string]any)["resourceVersion"] {
			return refuse(409, "the object has been modified")
		}
		k.store(r.PathValue("name"), o)
		return 200, o
	})
	return mux
}

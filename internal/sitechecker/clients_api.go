package sitechecker

import (
	"errors"
	"net/http"
)

// SetClients lets the panel group the sites by client.
func (h *APIHandler) SetClients(clients *Clients) {
	h.clients = clients
}

func (h *APIHandler) registerClients(mux *http.ServeMux) {
	for route, handler := range map[string]http.HandlerFunc{
		"GET /api/v1/clients":         h.listClients,
		"POST /api/v1/clients":        h.createClient,
		"PUT /api/v1/clients/{id}":    h.changeClient,
		"DELETE /api/v1/clients/{id}": h.deleteClient,
	} {
		mux.HandleFunc(route, h.requireAPIKey(func(w http.ResponseWriter, r *http.Request) {
			if h.clients == nil {
				writeAPIError(w, http.StatusConflict, "clients_unsupported", "clients work with STORAGE_TYPE=file")
				return
			}
			handler(w, r)
		}))
	}
}

func (h *APIHandler) listClients(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string][]Client{"items": h.clients.List()})
}

func (h *APIHandler) createClient(w http.ResponseWriter, r *http.Request) {
	h.saveClient(w, r, "", http.StatusCreated)
}

func (h *APIHandler) changeClient(w http.ResponseWriter, r *http.Request) {
	h.saveClient(w, r, r.PathValue("id"), http.StatusOK)
}

func (h *APIHandler) saveClient(w http.ResponseWriter, r *http.Request, id string, success int) {
	var input ClientInput
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	client, err := h.clients.Save(r.Context(), id, input)
	if err != nil {
		h.writeClientError(w, r, err)
		return
	}
	writeJSON(w, success, client)
}

func (h *APIHandler) deleteClient(w http.ResponseWriter, r *http.Request) {
	if err := h.clients.Delete(r.PathValue("id")); err != nil {
		h.writeClientError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *APIHandler) writeClientError(w http.ResponseWriter, r *http.Request, err error) {
	var undrawable *errUndrawable
	switch {
	case errors.Is(err, errNoClient):
		writeAPIError(w, http.StatusNotFound, "client_not_found", err.Error())
	case errors.Is(err, errClientExists):
		writeAPIError(w, http.StatusConflict, "client_exists", err.Error())
	case errors.Is(err, errClientName), errors.As(err, &undrawable):
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_name", err.Error())
	case errors.Is(err, errInvalidLanguage), errors.Is(err, errClientSites), errors.Is(err, errClientInterval), errors.Is(err, errClientParts), errors.Is(err, errTooManyClients):
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_client", err.Error())
	case errors.Is(err, errClientsNotSaved), errors.Is(err, errClientsUnreadable):
		h.logger.Error("Failed to save the clients", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "clients_not_saved", errClientsNotSaved.Error())
	default:
		h.writeStoreError(w, r, err)
	}
}

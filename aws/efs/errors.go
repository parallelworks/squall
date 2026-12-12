package efs

import (
	"cmp"
	"fmt"
	"net/http"

	"github.com/parallelworks/squall/fault"
)

type apiError struct {
	Status  int
	Code    string
	Message string
	// FileSystemID is the existing file system a FileSystemAlreadyExists names.
	FileSystemID string
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message) }

func clientError(status int, code, format string, args ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

func badRequest(format string, args ...any) *apiError {
	return clientError(http.StatusBadRequest, "BadRequest", format, args...)
}

func incompleteSignature(format string, args ...any) *apiError {
	return clientError(http.StatusBadRequest, "IncompleteSignatureException", format, args...)
}

func unknownOperation(what string) *apiError {
	return clientError(http.StatusNotFound, "UnknownOperationException", "squall: %s is not implemented", what)
}

func fileSystemNotFound(id string) *apiError {
	return clientError(http.StatusNotFound, "FileSystemNotFound", "File system '%s' does not exist.", id)
}

func fileSystemAlreadyExists(token, id string) *apiError {
	e := clientError(http.StatusConflict, "FileSystemAlreadyExists", "File system '%s' already exists with creation token '%s'", id, token)
	e.FileSystemID = id
	return e
}

func fileSystemInUse(id string) *apiError {
	return clientError(http.StatusConflict, "FileSystemInUse", "File system '%s' has mount targets; delete them before deleting the file system.", id)
}

func incorrectFileSystemState(fs *FileSystem) *apiError {
	return clientError(http.StatusConflict, "IncorrectFileSystemLifeCycleState",
		"File system '%s' is %s; it must be available.", fs.FileSystemID, fs.LifeCycleState)
}

func mountTargetNotFound(id string) *apiError {
	return clientError(http.StatusNotFound, "MountTargetNotFound", "Mount target '%s' does not exist.", id)
}

func mountTargetConflict(format string, args ...any) *apiError {
	return clientError(http.StatusConflict, "MountTargetConflict", format, args...)
}

func accessPointNotFound(id string) *apiError {
	return clientError(http.StatusNotFound, "AccessPointNotFound", "Access point '%s' does not exist.", id)
}

func subnetNotFound(id string) *apiError {
	return clientError(http.StatusBadRequest, "SubnetNotFound", "The subnet ID '%s' does not exist", id)
}

// faultError maps the fault package's generic reasons to EFS error codes; any other reason is the code itself.
func faultError(f fault.Fault) *apiError {
	status := cmp.Or(f.Status, http.StatusServiceUnavailable)
	code := f.Reason
	switch code {
	case "", "backendError":
		code = "InternalServerError"
		if status == http.StatusServiceUnavailable {
			code = "ServiceUnavailable"
		}
	case "rateLimitExceeded":
		code, status = "ThrottlingException", http.StatusTooManyRequests
	}
	return &apiError{Status: status, Code: code, Message: f.ErrorMessage()}
}

type errorJSON struct {
	ErrorCode    string `json:"ErrorCode"`
	Message      string `json:"Message"`
	FileSystemID string `json:"FileSystemId,omitzero"`
}

func writeError(w http.ResponseWriter, e *apiError) {
	w.Header().Set("X-Amzn-ErrorType", e.Code)
	writeJSON(w, e.Status, errorJSON{ErrorCode: e.Code, Message: e.Message, FileSystemID: e.FileSystemID})
}

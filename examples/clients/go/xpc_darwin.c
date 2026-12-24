//go:build darwin && cgo

#include <fcntl.h>
#include <xpc/xpc.h>

#include "_cgo_export.h"
#include "xpc_darwin.h"

void *xpc_dial(const char *service, const char *requirement, uintptr_t handle) {
	xpc_connection_t c = xpc_connection_create_mach_service(service, NULL, 0);
	int invalid = xpc_connection_set_peer_code_signing_requirement(c, requirement);
	xpc_connection_set_event_handler(c, ^(xpc_object_t event) {}); // the reply handler gets errors too
	xpc_connection_resume(c);
	if (invalid) {
		xpc_dial_close(c);
		return NULL;
	}
	xpc_object_t msg = xpc_dictionary_create(NULL, NULL, 0);
	xpc_connection_send_message_with_reply(c, msg, NULL, ^(xpc_object_t reply) {
		int fd = -1, status = XPC_DIAL_FAILED;
		const char *reason = "";
		if (reply == XPC_ERROR_CONNECTION_INVALID) {
			status = XPC_DIAL_NO_SERVICE;
		} else if (reply == XPC_ERROR_PEER_CODE_SIGNING_REQUIREMENT) {
			status = XPC_DIAL_WRONG_SERVER;
		} else if (xpc_get_type(reply) == XPC_TYPE_ERROR) {
			reason = xpc_dictionary_get_string(reply, XPC_ERROR_KEY_DESCRIPTION);
		} else if ((fd = xpc_dictionary_dup_fd(reply, "fd")) >= 0) {
			fcntl(fd, F_SETFD, FD_CLOEXEC);
			status = XPC_DIAL_OK;
		} else {
			reason = xpc_dictionary_get_string(reply, "error");
		}
		xpcReplied(handle, status, fd, (char *)(reason ? reason : "malformed reply"));
	});
	xpc_release(msg);
	return c;
}

void xpc_dial_close(void *connection) {
	xpc_connection_cancel((xpc_connection_t)connection);
	xpc_release((xpc_connection_t)connection);
}

//go:build darwin && cgo

#include <xpc/xpc.h>

#include "_cgo_export.h"
#include "listen_darwin.h"

void *xpc_listen(const char *service, uintptr_t handle) {
	xpc_connection_t listener = xpc_connection_create_mach_service(service, NULL, XPC_CONNECTION_MACH_SERVICE_LISTENER);
	xpc_connection_set_event_handler(listener, ^(xpc_object_t event) {
		if (event == XPC_ERROR_CONNECTION_INVALID) xpcFailed(handle);
		if (xpc_get_type(event) != XPC_TYPE_CONNECTION) return;
		xpc_connection_t client = (xpc_connection_t)event;
		xpc_connection_set_event_handler(client, ^(xpc_object_t msg) {
			// Anything else says that the client has gone.
			if (xpc_get_type(msg) == XPC_TYPE_DICTIONARY) {
				xpcMessage(handle, msg, xpc_connection_get_euid(client), xpc_connection_get_pid(client));
			}
		});
		xpc_connection_resume(client);
	});
	return listener;
}

void xpc_listen_start(void *listener) { xpc_connection_resume((xpc_connection_t)listener); }
void xpc_listen_cancel(void *listener) { xpc_connection_cancel((xpc_connection_t)listener); }

static void reply(xpc_object_t msg, void (^fill)(xpc_object_t)) {
	xpc_object_t r = xpc_dictionary_create_reply(msg);
	if (r == NULL) return; // the client didn't ask for one
	fill(r);
	xpc_connection_send_message(xpc_dictionary_get_remote_connection(msg), r);
	xpc_release(r);
}

void xpc_reply_fd(void *msg, int fd) {
	reply((xpc_object_t)msg, ^(xpc_object_t r) { xpc_dictionary_set_fd(r, "fd", fd); });
}

void xpc_reply_error(void *msg, const char *reason) {
	reply((xpc_object_t)msg, ^(xpc_object_t r) { xpc_dictionary_set_string(r, "error", reason); });
}

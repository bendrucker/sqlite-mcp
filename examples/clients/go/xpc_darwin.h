#pragma once

#include <stdint.h>

enum { XPC_DIAL_OK, XPC_DIAL_FAILED, XPC_DIAL_NO_SERVICE, XPC_DIAL_WRONG_SERVER };

// Asks service for a connection and calls xpcReplied once with handle. Returns
// NULL, and doesn't call it, when requirement doesn't parse.
void *xpc_dial(const char *service, const char *requirement, uintptr_t handle);
void xpc_dial_close(void *connection);

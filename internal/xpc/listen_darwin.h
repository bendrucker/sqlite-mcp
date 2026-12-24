#pragma once

#include <stdint.h>

void *xpc_listen(const char *service, uintptr_t handle);
void xpc_listen_start(void *listener);
void xpc_listen_cancel(void *listener);
void xpc_reply_fd(void *msg, int fd);
void xpc_reply_error(void *msg, const char *reason);

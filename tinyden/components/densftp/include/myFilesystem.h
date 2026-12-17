// wolfSSH "user filesystem" port (WOLFSSH_USER_FILESYSTEM): wolfSSH's SFTP
// server includes this file by name and calls these macros for all file
// access. `fs` is the per-connection densftp session (set with
// wolfSSH_SetFilesystemHandle), which knows the user's root directory.
// Paths are absolute within that root. Implemented in densftp_fs.c.
#pragma once

#include <dirent.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <sys/stat.h>
#include <sys/types.h>

typedef struct dsf_dir *dsf_dir_t;

int dsf_open(void *fs, const char *path, int flags, int mode);
int dsf_close(void *fs, int fd);
int dsf_pread(void *fs, int fd, unsigned char *buf, unsigned int sz, const unsigned int *off);
int dsf_pwrite(void *fs, int fd, const unsigned char *buf, unsigned int sz, const unsigned int *off);
int dsf_append(void *fs, int fd, const unsigned char *buf, unsigned int sz);
int dsf_fstat(void *fs, int fd, struct stat *st);
int dsf_stat(void *fs, const char *path, struct stat *st);
int dsf_ftruncate(void *fs, int fd, uint64_t size);
int dsf_truncate(void *fs, const char *path, uint64_t size);
int dsf_chmod(void *fs, const char *path, int mode);
int dsf_fchmod(void *fs, int fd, int mode);
int dsf_settime(void *fs, const char *path, uint32_t atime, uint32_t mtime);
int dsf_fsettime(void *fs, int fd, uint32_t atime, uint32_t mtime);
int dsf_mkdir(void *fs, const char *path, int mode);
int dsf_rmdir(void *fs, const char *path);
int dsf_remove(void *fs, const char *path);
int dsf_rename(void *fs, const char *from, const char *to);
int dsf_opendir(void *fs, dsf_dir_t *out, const char *path);
struct dirent *dsf_readdir(void *fs, dsf_dir_t d);
int dsf_closedir(void *fs, dsf_dir_t d);
void dsf_rewinddir(void *fs, dsf_dir_t d);

// wolfSSH leaves these to a user filesystem
struct WOLFSSH;
struct WS_SFTP_FILEATRB;
int SFTP_GetAttributes(void *fs, const char *fileName, struct WS_SFTP_FILEATRB *atr, unsigned char noFollow,
                       void *heap);
int SFTP_GetAttributes_Handle(struct WOLFSSH *ssh, int fd, char *name, struct WS_SFTP_FILEATRB *atr);

#define WS_DELIM '/'

// FILE-style access is only used by the SFTP client and key-file loading,
// neither of which densftp builds. Keep the type, refuse the calls.
#define WFILE void
#define WFOPEN(fs, f, fn, m) (-1)
#define WFCLOSE(fs, f) (0)
#define WFREAD(fs, b, s, a, f) (0)
#define WFWRITE(fs, b, s, a, f) (0)
#define WFSEEK(fs, s, o, w) (-1)
#define WFTELL(fs, s) (0)
#define WREWIND(fs, s) ((void)0)
#define WSEEK_END SEEK_END
#define WBADFILE NULL

#define WFD int
#define WOLFSSH_O_RDWR O_RDWR
#define WOLFSSH_O_RDONLY O_RDONLY
#define WOLFSSH_O_WRONLY O_WRONLY
#define WOLFSSH_O_APPEND O_APPEND
#define WOLFSSH_O_CREAT O_CREAT
#define WOLFSSH_O_TRUNC O_TRUNC
#define WOLFSSH_O_EXCL O_EXCL

#define WOPEN(fs, f, m, p) dsf_open((fs), (f), (m), (p))
#define WCLOSE(fs, fd) dsf_close((fs), (fd))
#define WPREAD(fs, fd, b, s, o) dsf_pread((fs), (fd), (b), (s), (o))
#define WPWRITE(fs, fd, b, s, o) dsf_pwrite((fs), (fd), (b), (s), (o))
#define WWRITE(fs, fd, b, s) dsf_append((fs), (fd), (const unsigned char *)(b), (s))
#define WFSTAT(fs, fd, b) dsf_fstat((fs), (fd), (b))
#define WTRUNCATE(fs, f, sz) dsf_truncate((fs), (f), (uint64_t)(sz))
#define WFTRUNCATE(fs, fd, sz) dsf_ftruncate((fs), (fd), (uint64_t)(sz))
#define WCHOWN(fs, f, u, g) (0)
#define WFCHOWN(fs, fd, u, g) (0)
#define WCHMOD(fs, f, m) dsf_chmod((fs), (f), (int)(m))
#define WFCHMOD(fs, fd, m) dsf_fchmod((fs), (fd), (int)(m))
#define WSETTIME(fs, f, a, m) dsf_settime((fs), (f), (uint32_t)(a), (uint32_t)(m))
#define WFSETTIME(fs, fd, a, m) dsf_fsettime((fs), (fd), (uint32_t)(a), (uint32_t)(m))

#define WSTAT_T struct stat
#define WSTAT(fs, p, b) dsf_stat((fs), (p), (b))
#define WLSTAT(fs, p, b) dsf_stat((fs), (p), (b)) // denfs paths never follow links
#define WMKDIR(fs, d, m) dsf_mkdir((fs), (d), (int)(m))
#define WRMDIR(fs, d) dsf_rmdir((fs), (d))
#define WREMOVE(fs, d) dsf_remove((fs), (d))
#define WRENAME(fs, o, n) dsf_rename((fs), (o), (n))
#define WGETCWD(fs, r, rSz) ((r) && (rSz) > 1 ? ((r)[0] = '/', (r)[1] = 0, (r)) : NULL)

#define WDIR dsf_dir_t
#define WOPENDIR(fs, h, c, d) dsf_opendir((fs), (c), (d))
#define WCLOSEDIR(fs, d) dsf_closedir((fs), *(d))
#define WREADDIR(fs, d) dsf_readdir((fs), *(d))
#define WREWINDDIR(fs, d) dsf_rewinddir((fs), *(d))

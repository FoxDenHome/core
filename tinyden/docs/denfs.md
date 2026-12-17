# denfs on-disk format (version 1)

denfs is a copy-on-write filesystem that mirrors itself across 1 to 4
devices ("members") and checksums everything it stores. The same C library
(`components/denfs`) runs in the firmware and in the Linux tool, so this
document is a guide to the code rather than an independent spec. Where they
disagree, the code wins.

All integers are little-endian. Checksums are XXH64 with seed 0 unless noted.

## Mirroring

Every block lives at the same address on every member. A write goes to all
present members; a read takes one copy, checks it against the checksum held by
its parent, and on a mismatch tries the other members, then rewrites the bad
copy from a good one. If no single member has a good copy of a multi-block
extent, denfs tries combining blocks from different members.

## Layout

| Block | Contents |
|---|---|
| 0 | Member header (first 512 bytes) |
| 1–8 | Superblock ring: commit `gen` goes to block `1 + gen % 8` |
| 9… | Tree nodes and file data |

The block size is a power of two from 4 KiB to 32 KiB. mkfs picks the
smallest one that keeps the in-memory free-space bitmap at or under 4 MiB.

There is no on-disk free-space map: at mount, denfs walks the tree and marks
every block it references.

### Member header (block 0)

| Offset | Size | Field |
|---|---|---|
| 0 | 8 | `DENFSDEV` |
| 8 | 4 | version (1) |
| 12 | 4 | block size |
| 16 | 16 | filesystem UUID |
| 32 | 16 | this member's UUID |
| 48 | 8 | total blocks |
| 56 | 8 | created (Unix seconds) |
| 64 | 32 | label, NUL-padded |
| 504 | 8 | XXH64 of bytes 0–503 |

### Superblock (blocks 1–8)

| Offset | Size | Field |
|---|---|---|
| 0 | 8 | `DENFSSB1` |
| 8 | 4 | version (1) |
| 12 | 4 | block size |
| 16 | 16 | filesystem UUID |
| 32 | 8 | generation (commit counter) |
| 40 | 8 | root node address |
| 48 | 8 | root node checksum |
| 56 | 1 | root level (0: the root is a leaf) |
| 57 | 1 | member slots in use |
| 64 | 8 | total blocks |
| 72 | 8 | next inode number |
| 80 | 8 | commit time (Unix seconds) |
| 88 | 32 | label |
| 120 | 4 × 32 | member slots: UUID (16), state (1), pad (7), `since_gen` (8) |
| 248 | 8 | free blocks at commit |
| 504 | 8 | XXH64 of bytes 0–503 |

Member states: 0 empty, 1 active (in sync), 2 missing, 3 resilvering.
`since_gen` is the generation at which a member left or started
resilvering.

Mount reads all eight slots on every member and uses the valid superblock with
the highest generation. A member whose own newest superblock is newer than the
generation at which the others saw it leave was written on its own (split
brain). Such a member is marked diverged and ignored. If an active member is
missing, the mount is read-only unless degraded mode is requested.

## The tree

One B+tree holds everything. Keys are 17 bytes and sort by
`(obj u64, type u8, off u64)`.

Node header (32 bytes): magic `DNOD` (u32 0x444f4e44), level u8, pad u8,
item count u16, generation u64, own address u64, data start u32, pad u32.

- Leaf items: key, data offset u16, data length u16. Item data is packed from
  the end of the block.
- Internal entries: key, child address u64, child checksum u64, child
  generation u64.

A node's checksum is the XXH64 of the whole block. It is stored in the parent
entry, or in the superblock for the root.

### Item types

| Type | Key | Data |
|---|---|---|
| 1 inode | `(ino, 1, 0)` | 84 bytes: mode, uid, gid, nlink, flags (u32 each), size u64, parent u64, atime, mtime, ctime, btime (i64), and their nanoseconds (u32 each) |
| 2 directory entries | `(dir, 2, ((h & 2^56−1) \| 1) << 8)` with `h` = XXH64(name, seed 0x64656e66) | one or more entries whose names share the hash: ino u64, mode u32, name length u16, name |
| 3 file chunk | `(ino, 3, chunk index)` | 64 KiB of file data: gen u64, length u32, XXH64 of the data u64, fragment count u8, flags u8, then up to 4 fragments (address u64, blocks u16), or the data itself (flag 1, at most 512 bytes) |
| 4 symlink | `(ino, 4, 0)` | target |
| 5 orphan | `(0, 5, ino)` | none: the inode was unlinked while open and is deleted at the next mount |

The root directory is inode 1. Inode numbers from 16 up are allocated from
the superblock's counter.

## Commits

Changes collect in memory: dirty nodes, and up to 64 KiB of buffered data
per chunk. A commit:

1. writes buffered file data to newly allocated blocks;
2. checksums dirty nodes bottom-up and writes them, sorted and coalesced;
3. flushes every member, writes the next superblock slot, and flushes again.

Nothing in the previous tree is overwritten, so a crash at any point leaves a
valid filesystem at the old or the new generation. Blocks the old tree still
references are freed only after the new superblock is written.

## Scrub

A scrub walks the tree and reads every node and data extent on every member,
checking each copy against its checksum and rewriting bad or stale copies
from a good one. It works in small steps so the filesystem stays usable.
Resilvering a member that came back or replaced another is the same walk.

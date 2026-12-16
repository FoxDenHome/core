package goscsi provides a device command interface. tapemgr's SCSI layer (`../../scsi`) is built on it.

Originally Platina Systems' goscsi, then FoxDen/goscsi (which added typed errors carrying sense data); now kept here, internal to tapemgr. The `scsi-id` example program was not carried over.

To regenerate CGO definitions of system headers,

```console
$ go generate ./godefs
```

---

*&copy; 2022 Platina Systems, Inc. All rights reserved.
Use of this source code is governed by this BSD-style [LICENSE](LICENSE).*

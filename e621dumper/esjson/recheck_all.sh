#!/usr/bin/env bash
set -ex

exec curl -v -XPOST --unix-socket=/var/run/opensearch-uds/opensearch.sock -H 'Content-Type: application/json' 'http://opensearch:9200/e621dumper_posts/_update_by_query?conflicts=proceed' --data-raw '{
    "script":
    {
        "source": "ctx._source.file_downloaded = false; ctx._source.sample_downloaded = false; ctx._source.preview_downloaded = false;",
        "lang": "painless"
    }
}'

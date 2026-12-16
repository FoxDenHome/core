#!/usr/bin/env bash
set -ex

OLDVER="${1-}"
NEWVER="${2-}"

if [ -z "$OLDVER" ]; then
	echo "Provide OLDVER"
	exit 1
fi

if [ -z "$NEWVER" ]; then
	echo "Provide NEWVER"
	exit 1
fi

curl -f -v -XPUT --unix-socket=/var/run/opensearch-uds/opensearch.sock -H 'Content-Type: application/json' "http://opensearch:9200/e621dumper_posts_$NEWVER" --data @index.json

curl -f -v -XPOST --unix-socket=/var/run/opensearch-uds/opensearch.sock 'http://opensearch:9200/_reindex?wait_for_completion=false' -H 'Content-Type: application/json' --data-raw "{
  \"source\": {
    \"index\": \"e621dumper_posts_$OLDVER\"
  },
  \"dest\": {
    \"index\": \"e621dumper_posts_$NEWVER\"
  }
}"

curl -f -v -XPOST --unix-socket=/var/run/opensearch-uds/opensearch.sock 'http://opensearch:9200/_aliases' -H 'Content-Type: application/json' --data-raw "{
    \"actions\" : [
        { \"add\": { \"index\": \"e621dumper_posts_$NEWVER\", \"alias\": \"e621dumper_posts\" } },
        { \"remove\": { \"index\" : \"e621dumper_posts_$OLDVER\", \"alias\": \"e621dumper_posts\" } }
    ]
}"

set +x
echo 'Run the following commands to delete the old indices:'
echo "curl -XDELETE --unix-socket=/var/run/opensearch-uds/opensearch.sock 'http://opensearch:9200/e621dumper_posts_$OLDVER'"

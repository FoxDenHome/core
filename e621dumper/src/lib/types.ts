export type TagType =
  | 'artist'
  | 'character'
  | 'contributor'
  | 'copyright'
  | 'general'
  | 'invalid'
  | 'lore'
  | 'meta'
  | 'species'
  | 'unknown';
export type TagClass = 'locked_tags' | 'tags';

// Fields that are always initialized (and explicitly mapped in esjson/index.json)
export const tagTypeMap: TagType[] = ['general', 'artist', 'unknown', 'copyright', 'character', 'species'];

// e621 tag category ID (from /tags.json) to tag type name
export const tagCategoryMap: Partial<Record<number, TagType>> = {
  0: 'general',
  1: 'artist',
  2: 'contributor',
  3: 'copyright',
  4: 'character',
  5: 'species',
  6: 'invalid',
  7: 'meta',
  8: 'lore',
};

export type FileURLKeys = 'file_url' | 'preview_url' | 'sample_url';
export type FileDownloadedKeys = 'file_downloaded' | 'preview_downloaded' | 'sample_downloaded';
export type FileDeletedKeys = 'file_deleted' | 'preview_deleted' | 'sample_deleted';
export type FileSizeKeys = 'file_size' | 'preview_size' | 'sample_size';

interface APIImageInfo {
  width?: number | null;
  height?: number | null;
}

interface APIOriginalFileInfo extends APIImageInfo {
  url?: string | null;
}

interface APIScaledFileInfo extends APIImageInfo {
  jpg?: string | null;
  webp?: string | null;
}

interface BasePost {
  id: number;
  sources?: string[];
  source?: string;
  children?: string[] | string;
}

export interface APIPost extends BasePost {
  tags?: string[];
  locked_tags?: string[];

  created_at: string;

  files: {
    meta: {
      md5?: string | null;
      ext?: string | null;
      size?: number | null;
      duration?: number | null;
      has_sample?: boolean;
    };
    original: APIOriginalFileInfo;
    preview: APIScaledFileInfo;
    sample: APIScaledFileInfo;
  };

  stats: {
    score: {
      up: number;
      down: number;
      total: number;
    };
    fav_count: number;
    comment_count: number;
    is_favorited?: boolean;
    vote?: number;
    hotness?: number;
  };

  has?: Record<string, boolean>;

  relationships?: {
    parent_id: number | null;
    children?: number[];
  };
}

export interface APITag {
  name: string;
  category: number;
}

export type OSPost = BasePost &
  Partial<Record<FileSizeKeys, number>> &
  Partial<Record<FileURLKeys, string>> &
  Record<FileDeletedKeys, boolean> &
  Record<FileDownloadedKeys, boolean> & {
    tags: string[];
    locked_tags: string[];

    tags_general: string[];
    tags_artist: string[];
    tags_unknown: string[];
    tags_copyright: string[];
    tags_character: string[];
    tags_species: string[];

    locked_tags_general: string[];
    locked_tags_artist: string[];
    locked_tags_unknown: string[];
    locked_tags_copyright: string[];
    locked_tags_character: string[];
    locked_tags_species: string[];

    score: number;

    created_at: string;

    refreshed_at: string;
    refreshed_by: string;
  };

export interface OSItem {
  _id: string;
  _source: OSPost;
}

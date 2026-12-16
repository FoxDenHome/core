acme_shared_zone zone=ngx_acme_shared:256k;
acme_issuer letsencrypt {
    uri https://acme-v02.api.letsencrypt.org/directory;
    contact ssl@__APP_DOMAIN__;
    state_path __FCV_STORAGE_ROOT__/acme;
    accept_terms_of_service;
}

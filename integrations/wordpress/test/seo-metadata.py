#!/usr/bin/env python3
"""Exercise the versioned release protocol over isolated real WordPress HTTPS."""
import base64
from datetime import datetime, timedelta, timezone
import hashlib
import hmac
from html.parser import HTMLParser
import http.client
import json
import os
from pathlib import Path
import socket
import ssl
import subprocess
import sys
from time import time
import urllib.parse
import uuid

HOST = 'wp.r4.test'
ADDRESS, PORT = os.environ['ARTEX_WP_FIXTURE_ADDR'].rsplit(':', 1)
assert ADDRESS == '127.0.0.1'
CERTIFICATE = ssl.create_default_context(cafile=os.environ['ARTEX_WP_FIXTURE_CERT'])
SECRET = base64.b64decode(os.environ['ARTEX_WP_FIXTURE_KEY'], validate=True)
REMOTE = os.environ['ARTEX_WP_FIXTURE_ID']
SITE = 'wp-fixture'
API = '/wp-json/artexseo/v3'
AUTH = 'Basic ' + base64.b64encode((
    'fixture-release:' + Path(os.environ['ARTEX_WP_FIXTURE_RELEASE_PASSWORD']).read_text().strip()
).encode()).decode()
V4 = 'WordPressPublish@4'


class LoopbackConnection(http.client.HTTPSConnection):
    def connect(self):
        transport = socket.create_connection((ADDRESS, int(PORT)), timeout=10)
        self.sock = self._context.wrap_socket(transport, server_hostname=HOST)


def request(path, payload=None, expected=200, public=False):
    connection = LoopbackConnection(HOST, context=CERTIFICATE, timeout=10)
    headers = {} if public else {'Authorization': AUTH}
    if payload is not None:
        headers['Content-Type'] = 'application/json'
    try:
        connection.request('GET' if payload is None else 'POST', path,
                           body=None if payload is None else encode(payload).encode('utf-8'), headers=headers)
        response = connection.getresponse()
        body = response.read()
        assert response.status == expected, (path.split('?', 1)[0], response.status, body[:300])
        return body.decode() if public else json.loads(body)
    finally:
        connection.close()


def encode(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':'))


def digest(value):
    return hashlib.sha256(value.encode()).hexdigest()


def proof(parts):
    return hmac.digest(SECRET, '\n'.join(map(str, parts)).encode(), 'sha256').hex()


def fields_hash(fields):
    return digest(''.join(key + '\0' + digest(str(fields[key])) + '\n' for key in sorted(fields)))


def fresh_id():
    return str(uuid.uuid4())


def query(path, params, **kwargs):
    return request(API + path + '?' + urllib.parse.urlencode(params), **kwargs)


def identity(seo=True):
    nonce = fresh_id()
    params = {'challenge': nonce}
    if seo:
        params['seo_metadata'] = '1'
    with_proof = query('/identity', params)
    parts = ['WordPressPublish@1', nonce, SITE, 'https://' + HOST, REMOTE, with_proof['user_id'],
             with_proof['capability_version'], ','.join(with_proof['actions'])]
    if 'media_contract' in with_proof:
        parts.append(with_proof['media_contract'])
    if 'inventory_contract' in with_proof:
        parts.append(with_proof['inventory_contract'])
    if 'managed_update_contract' in with_proof:
        rules = [rule['object_type'] + '|' + rule['prefix'] + '|' + ':'.join(rule['fields'])
                 for rule in with_proof['managed_update_rules']]
        parts += ['WordPressPublish@3', 'WordPressBody@3', ','.join(rules),
                  with_proof['managed_body_repair_contract']]
    if seo:
        parts += [with_proof[key] for key in ('seo_metadata_contract', 'seo_metadata_state',
                                             'seo_metadata_adapter', 'seo_metadata_capability_version')]
        parts += [','.join(with_proof['seo_metadata_fields']), with_proof['seo_metadata_reason'], with_proof['seo_metadata_output_owner']]
    assert with_proof['proof'] == proof(parts), 'identity capability or proof diverged'
    return with_proof


class PublicHead(HTMLParser):
    def __init__(self, source):
        super().__init__(convert_charrefs=True)
        self.head = self.in_title = False
        self.titles = []
        self.descriptions = []
        self.feed(source)

    def handle_starttag(self, tag, attrs):
        if tag == 'head':
            self.head = True
        if self.head and tag == 'title':
            self.in_title = True
            self.titles.append('')
        attributes = dict(attrs)
        if self.head and tag == 'meta' and (attributes.get('name') or '').lower() == 'description':
            self.descriptions.append(attributes.get('content', ''))

    def handle_endtag(self, tag):
        if tag == 'head':
            self.head = False
        if tag == 'title':
            self.in_title = False

    def handle_data(self, data):
        if self.in_title:
            self.titles[-1] += data

    def record(self):
        return {'title_count': len(self.titles), 'title': self.titles[0] if self.titles else '',
                'description_count': len(self.descriptions), 'description': self.descriptions[0] if self.descriptions else ''}


def head(path):
    return PublicHead(request(path, public=True)).record()


def read_object(profile, object_id, path, kind='post', seo=True, managed=False):
    nonce, expires = fresh_id(), int(time() * 1000) + 8000
    contract = V4 if seo else 'WordPressPublish@3' if managed else 'WordPressPublish@1'
    params = {'challenge': nonce, 'expires_ms': expires, 'path': path}
    if seo:
        params['seo_metadata'] = '1'
    if managed:
        cap = profile['capability_version']
        params['proof'] = proof([contract, 'read', nonce, expires, SITE, REMOTE, cap, kind, object_id, path])
        params['kind'] = kind
        reply = query(f'/managed-objects/{object_id}', params)
        assert reply['proof'] == proof([contract, 'object', nonce, SITE, REMOTE, cap, digest(reply['payload'])])
        return json.loads(reply['payload'])
    params['proof'] = proof([contract, 'read', nonce, expires, SITE, REMOTE, object_id, path])
    return query(f'/objects/{object_id}', params)


def create_grant(profile, action, object_id, kind, previous, fields):
    now = datetime.now(timezone.utc).replace(microsecond=0)
    draft = action == 'create_reviewed_draft'
    release = fresh_id()
    return {'release_id': release, 'contract_version': 'AutonomousDraftPermit@1' if draft else 'AutonomousRelease@1',
            'approval_id': fresh_id(), 'approval_version': 1, 'site_id': SITE, 'task_id': fresh_id(),
            'proposal_id': fresh_id(), 'proposal_revision': 1, 'policy_id': fresh_id(), 'policy_revision': 1,
            'content_hash': digest('fixture content'), 'source_hash': digest('fixture source'), 'qa_hash': digest('fixture independent QA'),
            'remote_site_identity': REMOTE, 'connection_id': fresh_id(), 'connection_revision': 1,
            'capability_version': profile['capability_version'], 'remote_object_type': kind,
            'remote_object_id': object_id, 'remote_object_revision': previous.get('remote_version', ''),
            'expected_before_hash': fields_hash(previous.get('fields', {})), 'expected_after_hash': fields_hash(fields),
            'allowed_action': action, 'idempotency_key': digest(release),
            'issued_at': now.isoformat(), 'expires_at': (now + timedelta(seconds=120)).isoformat(), 'revoked_at': None}


def related_grant(first, action, previous, fields):
    release = fresh_id()
    return first | {'release_id': release, 'contract_version': 'AutonomousRelease@1', 'remote_object_id': previous['remote_object_id'],
                    'remote_object_revision': previous['remote_version'], 'allowed_action': action,
                    'expected_before_hash': fields_hash(previous['fields']), 'expected_after_hash': fields_hash(fields),
                    'idempotency_key': digest(release)}


def release(grant, fields, path, *, parent=None, original=None, expected=201):
    wire = {'contract_version': V4, 'grant': grant, 'path': path, 'fields': fields}
    if parent is not None:
        wire['parent_operation_id'] = parent
    if original is not None:
        wire['seo_original_head'] = original
    payload = encode(wire)
    now = int(time() * 1000)
    release_id, hashed, fence = grant['release_id'], digest(payload), digest('fixture fence')
    return request(API + '/releases', {'release_id': release_id, 'fence': fence, 'issued_ms': now,
                   'expires_ms': now + 7000, 'payload_sha256': hashed, 'payload': payload,
                   'signature': proof(['WordPressPublish@1', release_id, SITE, REMOTE, fence, now, now + 7000, hashed])}, expected=expected)


def native():
    profile, legacy = identity(), identity(False)
    assert profile['seo_metadata_state'] == 'supported' and profile['seo_metadata_fields'] == ['meta_description', 'seo_title'], profile
    assert profile['seo_metadata_output_owner'] == 'bridge_native' and profile['seo_metadata_reason'] == ''
    assert profile['capability_version'] == legacy['capability_version'] and not any(key.startswith('seo_metadata_') for key in legacy)
    adapter = {'seo_adapter': profile['seo_metadata_adapter'], 'seo_adapter_version': profile['seo_metadata_capability_version']}
    page_id = int(os.environ['ARTEX_WP_FIXTURE_SEO_PAGE'])
    page_path = '/rc1-seo-managed/'
    before = read_object(profile, page_id, page_path, 'page', managed=True)
    old = read_object(legacy, page_id, page_path, 'page', seo=False, managed=True)
    assert before['fields'] == old['fields'] | adapter and before['remote_version'] == old['remote_version'], (before, old)
    original = head(page_path)
    assert original['title_count'] == 1 and original['description_count'] == 0, original
    after_fields = before['fields'] | {'seo_title': '已批准 &amp; 页面 SEO 标题', 'meta_description': ''}
    update = create_grant(profile, 'update_published_post', page_id, 'page', before, after_fields)
    update['page_update_admission_id'] = fresh_id()
    applied = release(update, after_fields, page_path, original=original)
    assert applied['seo_metadata_adapter'] == adapter['seo_adapter'] and applied['seo_metadata_capability_version'] == adapter['seo_adapter_version']
    assert applied['seo_original_head'] == original
    echoed = release(update, after_fields, page_path, original=original, expected=200)
    assert applied == echoed == request(API + '/releases/' + update['release_id'])
    updated = read_object(profile, page_id, page_path, 'page', managed=True)
    assert updated['remote_revision_id'] == applied['remote_revision_id'] and updated['fields'] == after_fields
    assert updated['user_id'] == before['user_id'] and updated['fields']['title'] == before['fields']['title']
    assert head(page_path) == {'title_count': 1, 'title': after_fields['seo_title'], 'description_count': 1, 'description': ''}
    restore = related_grant(update, 'restore_release_update', updated, before['fields'])
    wp = os.environ['ARTEX_WP_FIXTURE_RELEASE_CLI']
    subprocess.run([wp, 'post', 'meta', 'update', str(page_id), '_artexseo_meta_description', '编辑人员的新说明'], check=True, stdout=subprocess.DEVNULL)
    rejected = release(restore, before['fields'], page_path, parent=update['release_id'], original=original, expected=409)
    assert rejected['code'] == 'artexseo_object_version_changed', rejected
    assert head(page_path)['description'] == '编辑人员的新说明'
    subprocess.run([wp, 'post', 'meta', 'update', str(page_id), '_artexseo_meta_description', ''], check=True, stdout=subprocess.DEVNULL)
    mismatch = dict(original, title='不同的公开基线')
    rejected = release(restore, before['fields'], page_path, parent=update['release_id'], original=mismatch, expected=409)
    assert rejected['code'] == 'artexseo_parent_changed', rejected
    restored = release(restore, before['fields'], page_path, parent=update['release_id'], original=original)
    assert restored == request(API + '/releases/' + restore['release_id'])
    assert read_object(profile, page_id, page_path, 'page', managed=True)['fields'] == before['fields'] and head(page_path) == original

    path = '/rc1-seo-draft/'
    fields = {'title': '原生文章标题', 'content': '<!-- wp:paragraph -->\n<p>测试正文。</p>\n<!-- /wp:paragraph -->',
              'status': 'draft', 'seo_title': '独立文章 SEO 标题', 'meta_description': '公开摘要 & 介绍'} | adapter
    draft_grant = create_grant(profile, 'create_reviewed_draft', 0, 'post', {}, fields)
    draft = release(draft_grant, fields, path)
    stored = read_object(profile, draft['remote_object_id'], path)
    assert stored['fields'] == fields and request(path, expected=404, public=True).count(fields['seo_title']) == 0
    published_fields = fields | {'status': 'publish'}
    publish_grant = related_grant(draft_grant, 'publish_owned_draft', stored, published_fields)
    published = release(publish_grant, published_fields, path, parent=draft_grant['release_id'])
    first = {'contract_version': V4, 'grant': draft_grant, 'path': path, 'fields': fields}
    Path(os.environ['ARTEX_WP_FIXTURE_RC1_COMMAND']).write_text(encode(first))
    assert read_object(profile, published['remote_object_id'], path)['fields'] == published_fields
    assert head(path) == {'title_count': 1, 'title': fields['seo_title'], 'description_count': 1, 'description': fields['meta_description']}
    print('RC1 native metadata writes: 4 (managed update/restore, draft/publish)', flush=True)


def conflict():
    profile = identity()
    assert profile['seo_metadata_state'] == 'unsupported' and profile['seo_metadata_fields'] == [], profile
    assert profile['seo_metadata_reason'] == 'seo_plugin_conflict' and profile['seo_metadata_output_owner'] == 'Yoast SEO'
    fields = {'title': '冲突状态拒绝写入', 'content': '<!-- wp:paragraph -->\n<p>测试正文。</p>\n<!-- /wp:paragraph -->',
              'status': 'draft', 'seo_title': '冲突状态不得生成标题', 'meta_description': '不得输出',
              'seo_adapter': profile['seo_metadata_adapter'], 'seo_adapter_version': profile['seo_metadata_capability_version']}
    denied = release(create_grant(profile, 'create_reviewed_draft', 0, 'post', {}, fields), fields, '/rc1-seo-draft/', expected=409)
    assert denied['code'] == 'artexseo_seo_adapter_changed', denied
    if sys.argv[-1] == 'after-native':
        rendered = head('/rc1-seo-draft/')
        assert rendered['title_count'] == 1 and rendered['description_count'] <= 1
        assert rendered['title'] != '独立文章 SEO 标题' and rendered['description'] != '公开摘要 & 介绍', rendered


if sys.argv[1] == 'native':
    native()
else:
    conflict()

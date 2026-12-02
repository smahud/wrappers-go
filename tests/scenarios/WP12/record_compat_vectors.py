#!/usr/bin/env python3
"""Records compat_vectors.json: the observable behaviour of common/compat.py for WP12 (TRANSLATIONS-001..003,
TRANSLATIONS-017/018, STREAMING-019/020, CONTRACT-009/039).

The reference tree is read-only and is never executed. Run this against an ISOLATED COPY of the three source files
(design section 5.3), from a directory outside the reference tree:

    mkdir -p $TMP/refcopy/common/model && : > $TMP/refcopy/common/__init__.py
    cp <ref>/common/compat.py            $TMP/refcopy/common/compat.py
    cp <ref>/common/model/errors.py <ref>/common/model/contracts.py $TMP/refcopy/common/model/
    echo 'from .errors import classify_upstream_error' > $TMP/refcopy/common/model/__init__.py
    PYTHONDONTWRITEBYTECODE=1 python3 -I record_compat_vectors.py $TMP/refcopy > compat_vectors.json

time.time is pinned to 1700000000.5 so resp_/msg_/rsn_ ids are resp_1700000000500 etc.
"""
import asyncio
import itertools
import json
import logging
import os
import sys

logging.disable(logging.CRITICAL)

root = sys.argv[1]
sys.path.insert(0, root)
from common import compat  # noqa: E402

PINNED = 1700000000.5
compat.time.time = lambda: PINNED


def setenv(layer, mode):
    for name, v in (('COMPATIBILITY_LAYER', layer), ('RESPONSES_UPSTREAM_MODE', mode)):
        if v is None:
            os.environ.pop(name, None)
        else:
            os.environ[name] = v


LAYERS = [None, '', '   ', '1', '2', '3', ' 2 ', '0', '4', 'openai', 'auto', 'TRUE', '01']
MODES = [None, '', '   ', 'auto', 'AUTO', ' Native ', 'native', 'chat', 'Chat', 'bogus']


def env_cases():
    out = []
    for layer, mode in itertools.product(LAYERS, MODES):
        setenv(layer, mode)
        c = {'layer': layer, 'mode': mode}
        try:
            c['validate'] = compat.validate_compat_layer()
        except ValueError as e:
            c['validate_error'] = str(e)
        c['layer_effective'] = compat.compat_layer()
        try:
            c['mode_value'] = compat.responses_upstream_mode()
        except ValueError as e:
            c['mode_error'] = str(e)
        try:
            c['native'] = compat.responses_use_native_upstream()
        except ValueError as e:
            c['native_error'] = str(e)
        c['openai'] = compat.is_openai_upstream()
        c['anthropic'] = compat.is_anthropic_upstream()
        c['auto'] = compat.is_auto_discovery()
        out.append(c)
    setenv(None, None)
    return out


PAYLOADS = [
    'null', '""', '"Not Found"', '"  404 NOT FOUND "', '"not found"', '"route does not exist"', '"model not found"',
    '{"detail": "Not found"}', '{"detail": " NOT FOUND "}', '{"detail": "Model not found"}', '{"detail": null}',
    '{"error": {"code": "route_not_found"}}', '{"error": {"code": "ENDPOINT_NOT_FOUND"}}',
    '{"error": {"code": "path_not_allowed", "message": "x"}}', '{"error": {"code": "model_not_found"}}',
    '{"error": {"code": null}}', '{"error": "route_not_found"}', '{"error": {"message": "Page Not Found"}}',
    '{"error": {"message": "function abc not found for account 123"}}',
    '{"error": {"message": "model x not found for account"}}', '{"message": "Route /v1/responses not found"}',
    '{}', '[]', '123', '{"error": {}}', '{"error": null, "detail": "not found"}',
]
STATUSES = [200, 201, 400, 401, 402, 403, 404, 405, 408, 409, 410, 422, 429, 500, 501, 502, 503]


def fallback_cases():
    """cases: [layer, mode, status, payload index, allowed (bool) | error text]."""
    out = []
    for layer, mode in [(None, None), ('1', 'auto'), ('1', 'native'), ('1', 'chat'), ('2', 'auto'), ('1', 'bogus')]:
        setenv(layer, mode)
        for status in STATUSES:
            for i, p in enumerate(PAYLOADS):
                try:
                    res = compat.responses_chat_fallback_allowed(status, json.loads(p))
                except ValueError as e:
                    res = str(e)
                out.append([layer, mode, status, i, res])
    setenv(None, None)
    return {'payloads': PAYLOADS, 'cases': out}


def chunk(delta=None, finish=None, **extra):
    c = {'choices': [{'index': 0, 'delta': delta or {}, 'finish_reason': finish}]}
    c.update(extra)
    return 'data: ' + json.dumps(c) + '\n\n'


def data(obj):
    return 'data: ' + json.dumps(obj) + '\n\n'


DONE = 'data: [DONE]\n\n'

STREAMS = {
    'text': [chunk({'role': 'assistant'}), chunk({'content': 'Hel'}), chunk({'content': 'lo'}), chunk({}, 'stop'), DONE],
    'text_unicode': [chunk({'content': 'héllo 界 \U0001F600 "q" \\ /'}), chunk({}, 'stop'), DONE],
    'reasoning_then_text': [chunk({'reasoning_content': 'think '}), chunk({'reasoning': 'more'}),
                            chunk({'content': 'ans'}), chunk({}, 'stop'), DONE],
    'reasoning_only': [chunk({'reasoning_content': 'only thoughts'}), chunk({}, 'stop'), DONE],
    'empty_reasoning_str_wins': [chunk({'reasoning_content': '', 'reasoning': 'ignored'}), chunk({'content': 'x'}),
                                 chunk({}, 'stop'), DONE],
    'single_tool': [
        chunk({'tool_calls': [{'index': 0, 'id': 'call_a', 'function': {'name': 'get_weather', 'arguments': ''}}]}),
        chunk({'tool_calls': [{'index': 0, 'function': {'arguments': '{"city":'}}]}),
        chunk({'tool_calls': [{'index': 0, 'function': {'arguments': '"Paris"}'}}]}),
        chunk({}, 'tool_calls'), DONE],
    'parallel_tools_fragmented_names': [
        chunk({'content': 'calling'}),
        chunk({'tool_calls': [{'index': 0, 'id': 'c0', 'function': {'name': 'al'}},
                              {'index': 1, 'id': 'c1', 'function': {'name': 'beta', 'arguments': '{}'}}]}),
        chunk({'tool_calls': [{'index': 0, 'function': {'name': 'pha', 'arguments': '{"x":1}'}}]}),
        chunk({}, 'tool_calls'), DONE],
    'tool_without_id_and_later_id': [
        chunk({'tool_calls': [{'index': 0, 'function': {'name': 'f', 'arguments': 'a'}}]}),
        chunk({'tool_calls': [{'index': 0, 'id': 'late_id', 'function': {'arguments': 'b'}}]}),
        chunk({}, 'stop'), DONE],
    'tool_index_missing_and_gap': [
        chunk({'tool_calls': [{'function': {'name': 'first', 'arguments': '1'}}]}),
        chunk({'tool_calls': [{'index': 3, 'id': 'x3', 'function': {'name': 'third', 'arguments': '3'}}]}),
        chunk({}, 'stop'), DONE],
    'reasoning_text_and_tool_order': [
        chunk({'tool_calls': [{'index': 0, 'id': 'c0', 'function': {'name': 'f', 'arguments': '{}'}}]}),
        chunk({'reasoning_content': 'r'}), chunk({'content': 't'}), chunk({}, 'tool_calls'), DONE],
    'tool_non_string_args_ignored': [
        chunk({'tool_calls': [{'index': 0, 'id': 'c', 'function': {'name': 5, 'arguments': {'a': 1}}}]}),
        chunk({}, 'stop'), DONE],
    'error_type_frame': [chunk({'content': 'partial'}), data({'type': 'error', 'error': {'message': 'boom'}}), DONE],
    'error_type_frame_str': [data({'type': 'error', 'error': 'plain failure'}), DONE],
    'error_type_frame_no_message': [data({'type': 'error', 'error': {'code': 'x'}}), chunk({}, 'stop'), DONE],
    'error_type_frame_empty': [data({'type': 'error'}), chunk({}, 'stop'), DONE],
    'error_bare': [data({'error': {'message': 'quota'}}), DONE],
    'error_bare_str': [data({'error': 'rate limited'}), DONE],
    'error_bare_no_message': [data({'error': {'code': 429}}), DONE],
    'error_bare_empty_message': [data({'error': {'message': ''}}), DONE],
    'error_with_choices_is_chunk': [data({'error': {'message': 'ignored'}, 'choices': [{'delta': {'content': 'x'}}]}),
                                    chunk({}, 'stop'), DONE],
    'error_long_message': [data({'error': {'message': 'e' * 2500}}), DONE],
    'error_long_unicode_message': [data({'error': {'message': '界' * 2500}}), DONE],
    'error_last_wins': [data({'error': {'message': 'first'}}), data({'error': {'message': 'second'}}), DONE],
    'truncated_no_done_no_finish': [chunk({'content': 'half'})],
    'finish_without_done': [chunk({'content': 'ok'}), chunk({}, 'stop')],
    'done_without_finish': [chunk({'content': 'ok'}), DONE],
    'empty_stream': [],
    'only_done': [DONE],
    'comments_and_garbage': [': heartbeat\n\n', 'data: not json\n\n', 'data: [1,2]\n\n', 'data: "str"\n\n', 'data:\n\n',
                             'event: ping\n\n', data({'choices': []}), data({'choices': [None]}),
                             data({'id': 'x'}), chunk({'content': 'z'}), chunk({}, 'stop'), DONE],
    'multi_data_lines_in_one_frame': [
        'data: ' + json.dumps({'choices': [{'delta': {'content': 'a'}}]}) + '\ndata: ' +
        json.dumps({'choices': [{'delta': {'content': 'b'}}]}) + '\n\n', chunk({}, 'stop'), DONE],
    'crlf_frames': [chunk({'content': 'a'}).replace('\n', '\r\n'), chunk({}, 'stop').replace('\n', '\r\n'),
                    DONE.replace('\n', '\r\n')],
    'data_without_space': ['data:' + json.dumps({'choices': [{'delta': {'content': 'a'}, 'finish_reason': 'stop'}]})
                           + '\n\n'],
    'non_str_content_ignored': [chunk({'content': 5}), chunk({'content': None}), chunk({'content': ['x']}),
                                chunk({}, 'length'), DONE],
    'finish_reason_null_then_empty_str': [chunk({'content': 'a'}, None), chunk({'content': 'b'}, ''), DONE],
    'usage_ignored': [chunk({'content': 'a'}, 'stop', usage={'prompt_tokens': 3, 'completion_tokens': 4}), DONE],
    'delta_null': [data({'choices': [{'delta': None, 'finish_reason': 'stop'}]}), DONE],
    'two_reasoning_then_text_then_tool': [chunk({'reasoning_content': 'a'}), chunk({'reasoning_content': 'b'}),
                                          chunk({'content': 'c'}),
                                          chunk({'tool_calls': [{'index': 0, 'id': 'T', 'function': {'name': 'n'}}]}),
                                          chunk({}, 'tool_calls'), DONE],
    'content_after_done': [chunk({'content': 'a'}), DONE, chunk({'content': 'late'}, 'stop')],
}


async def run_stream(frames):
    async def gen():
        for f in frames:
            yield f
    out = []
    async for f in compat.translate_openai_chat_sse_to_responses(gen(), 'test-model'):
        out.append(f)
    return out


def stream_cases():
    out = []
    for name, frames in STREAMS.items():
        try:
            frames_out = asyncio.run(run_stream(frames))
            out.append({'name': name, 'frames': frames, 'out': frames_out})
        except Exception as e:  # reference raises: recorded so the Go side proves it fails instead of fabricating
            out.append({'name': name, 'frames': frames, 'raises': type(e).__name__})
    return out


def misc_cases():
    return {
        'messages_path_full_v1': compat.upstream_messages_path('full_v1'),
        'messages_path_no_v1': compat.upstream_messages_path('no_v1'),
        'messages_path_other': compat.upstream_messages_path('x'),
    }


json.dump({'pinned_time': PINNED, 'env': env_cases(), 'fallback': fallback_cases(), 'streams': stream_cases(),
           'misc': misc_cases()}, sys.stdout, ensure_ascii=False, separators=(',', ':'))

#!/usr/bin/env python3
"""Records ctx_vectors.json: parse_context_error / plan_context_recovery of common/context_recovery.py for WP12
(RESPONSES-026, RESPONSES-027, RESPONSES-028, RESPONSES-031).

The reference tree is read-only and is never executed. Run this against an ISOLATED COPY (design section 5.3):

    mkdir -p $TMP/refcopy/common/model && : > $TMP/refcopy/common/__init__.py
    cp <ref>/common/context_recovery.py $TMP/refcopy/common/
    cp <ref>/common/model/metadata.py   $TMP/refcopy/common/model/ && : > $TMP/refcopy/common/model/__init__.py
    PYTHONDONTWRITEBYTECODE=1 python3 -I record_ctx_vectors.py $TMP/refcopy > ctx_vectors.json
"""
import json
import logging
import sys
from dataclasses import asdict

logging.disable(logging.CRITICAL)
sys.path.insert(0, sys.argv[1])
from common import context_recovery as cr  # noqa: E402

TEXTS = [
    "This model's maximum context length is 10000 tokens. However, you requested 12000 tokens (8000 in the messages, 4000 in the completion).",
    "maximum context length is 1,234 tokens", "maximum context length is 1,23 tokens", "maximum context length is 1234,567 tokens",
    "maximum context length is 12,345,678 tokens", "maximum context length is 1,234,567,890,123,456,789 tokens",
    "maximum context length is 1,234,567,890,123,456,789,012 tokens", "maximum context length is 123456789012345678 tokens",
    "maximum context length is 1234567890123456789 tokens", "maximum context length is 1M tokens",
    "maximum context length is 8.5k tokens", "maximum context length is 10000. tokens", "maximum context length is 10000.5",
    "maximum context length is 10000, then", "maximum context length is 10,000,5", "maximum context length is x10000",
    "maximum context length is 10000x", "maximum context length is _10000", "maximum context length is .5",
    "maximum context length is 1.", "max context window: 4,096", "Maximum Context Length of 2048", "MAX CONTEXT LENGTH = 100",
    "max context length:100", "maximum context length 7", "maximum context length is 100", "max context windows 5",
    "maximum   context   length   is   99", "maximum context length is 0", "maximum context length is 007",
    "5000 tokens in the prompt", "5000 prompt tokens", "5000 input tokens", "5000 in the input", "5000 in messages",
    "5,000 tokens in the messages", "5000 token in the messages", "5000 tokens in prompt", "input token count is 300",
    "prompt length: 12", "messages tokens = 7", "input tokens are 44", "prompt count 9", "input length 55", "INPUT TOKEN COUNT IS 3",
    "prompt is too long: 213456 tokens > 200000 maximum", "Prompt is too long: 213,456 tokens>200,000", "prompt is too long:5 token > 3",
    "prompt is too long: 5 tokens > 3x", "prompt is too long: 1M tokens > 3",
    "input length and max_tokens exceed context limit: 188240 + 4000 > 190000, decrease input length or max_tokens",
    "input tokens and max_tokens exceed context length: 10 + 20 > 30",
    "input length\nmax_tokens context limit: 1 + 2 > 3", "input length max_tokens\ncontext limit: 1 + 2 > 3",
    "input length x max_tokens y context limit z: 7+8>9", "input length max_tokens context limit: 1 + 2 > 3 and max_tokens must be at most 77",
    "max_tokens must be less than or equal to 4096", "max_completion_tokens should be at most 8192",
    "max_tokens is limited to 4,096", "max_output_tokens cannot exceed 1000", "max_tokens must not exceed 2048",
    "max_tokens must have <= 100", "max_tokens must be ≤ 55", "max_tokens: 'must be at most 9'", "max_tokens `must be at most 9`",
    "max_tokens \"must be at most 9\"", "max_tokens must be at least 4096", "max_tokens must be at most 4096.5",
    "maximum output tokens is 2000", "maximum completion length of 500", "Maximum Output Length: 12", "maximum output tokens 5k",
    "context length exceeded", "context window limit exceeded", "Context limit was exceeded", "Prompt is too long", "the prompt is too long for this model",
    "context length of the model was exceeded by 5", "Context Window... Exceed", "context length\nexceeded",
    "something else entirely", "", "maximum context length", "max tokens 5", "tokens in the prompt",
    "maximum context length is 10000 tokens; input tokens: 9000; max_tokens must be less than or equal to 500",
    "maximum context length is 100, 5000 input tokens", "5000 input tokens, maximum context length is 100",
    "maximum context length is 100 maximum context length is 200", "x" * 15990 + " maximum context length is 100",
    "x" * 16005 + " maximum context length is 100", "maximum context length is 100 " + "y" * 17000,
    "İNPUT tokens count is 5", "ſystem prompt is too long", "maxK context length is 5",
]

STATUSES_FULL = [400]
STATUSES_SAMPLE = [200, 401, 404, 413, 422, 429, 500]


def shapes(text):
    out = []
    out.append(json.dumps({'error': {'message': text}}))
    out.append(json.dumps({'message': text}))
    out.append(json.dumps({'detail': text}))
    out.append(json.dumps({'error': {'code': 'context_length_exceeded', 'message': text}}))
    out.append(json.dumps({'error': {'type': 'invalid_request_error', 'message': text, 'max_context_length': 5000,
                                     'prompt_tokens': 100, 'max_output_tokens': 77}}))
    out.append(json.dumps({'error': {'message': 'outer', 'metadata': {'raw': json.dumps({'error': {'message': text}})}}}))
    out.append(json.dumps({'error': 'plain string error ' + text}))
    out.append(text)  # not JSON (or JSON when the text happens to be): decoded as {'message': text}
    out.append(json.dumps({'error': {'message': text, 'detail': 'maximum context length is 1'}}))
    out.append(json.dumps({'error': {'message': '', 'detail': text}}))
    out.append(json.dumps({'error': [text]}))
    return out


EXTRA_BODIES = [
    # structured provider facts
    '{"error":{"code":"context_length_exceeded","max_context_length":"8000","prompt_tokens":"700"}}',
    '{"error":{"code":"prompt_too_long","context_length":4096,"input_tokens":4000,"max_output_tokens":0}}',
    '{"error":{"code":"max_tokens_exceeded","max_output_tokens":"12"}}',
    '{"error":{"code":"CONTEXT_LENGTH_EXCEEDED"}}', '{"error":{"type":"prompt_too_long"}}', '{"error":{"code":"other"}}',
    '{"error":{"code":null,"type":"max_tokens_exceeded"}}', '{"error":{"code":5}}', '{"code":"context_length_exceeded"}',
    '{"error":{"code":"context_length_exceeded","max_context_length":true,"prompt_tokens":-1}}',
    # NVIDIA details shape
    '{"details":{"type":"context_length","limit":1048576,"actual":1129054}}',
    '{"error":{"details":{"type":"context_length","limit":1048576,"actual":1129054}}}',
    '{"error":{"error":{"details":{"type":"context_length","limit":10,"actual":20}}}}',
    '{"details":{"type":"context_length"}}', '{"details":{"type":"context_length","limit":0,"actual":0}}',
    '{"details":{"type":"context_length","limit":"123","actual":"456"}}', '{"details":{"type":"context_length","limit":-5,"actual":true}}',
    '{"details":{"type":"other","limit":5,"actual":6}}', '{"details":null,"error":{"details":{"type":"context_length","limit":9,"actual":10}}}',
    '{"details":[],"error":{"details":{"type":"context_length","limit":9,"actual":10}}}',
    '{"details":{"type":"context_length","limit":100,"actual":50},"error":{"message":"maximum context length is 70 tokens (60 in the messages)"}}',
    '{"details":{"type":"context_length","limit":100,"actual":50},"error":{"code":"context_length_exceeded"}}',
    # FastAPI validation lists
    '{"detail":[{"type":"less_than_equal","loc":["body","max_tokens"],"ctx":{"le":8192}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["body","max_tokens"],"ctx":{"le":8192}},{"type":"less_than_equal","loc":["body","max_completion_tokens"],"ctx":{"le":4096}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["body","tools",0,"max_tokens"],"ctx":{"le":10}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["tools","max_tokens"],"ctx":{"le":10}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["max_tokens"],"ctx":{"le":10}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["body","max_tokens","max_tokens"],"ctx":{"le":10}}]}',
    '{"detail":[{"type":"greater_than_equal","loc":["body","max_tokens"],"ctx":{"ge":4096}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["body","max_tokens"],"ctx":{"le":"256"}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["body","max_tokens"],"ctx":{"le":0}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["body","max_tokens"],"ctx":{"le":true}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["body","max_tokens"]}]}',
    '{"detail":[{"type":"less_than_equal","loc":[],"ctx":{"le":5}}]}', '{"detail":[{"type":"less_than_equal","loc":"body.max_tokens","ctx":{"le":5}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["body","max_tokens"],"ctx":[5]}]}', '{"detail":[5,"x",null]}',
    '{"detail":[]}', '{"detail":[{"type":"missing","loc":["body","model"],"msg":"Field required","input":{"max_tokens":99999999}}]}',
    '{"detail":[{"type":"less_than_equal","loc":["body","max_tokens"],"ctx":{"le":50},"input":"maximum context length is 7"}],"message":"maximum context length is 70"}',
    # metadata.raw
    '{"error":{"metadata":{"raw":"{\\"error\\":{\\"message\\":\\"maximum context length is 321\\"}}"}}}',
    '{"error":{"message":"maximum context length is 10","metadata":{"raw":"{\\"error\\":{\\"message\\":\\"maximum context length is 321\\"}}"}}}',
    '{"error":{"message":"maximum context length is 10","metadata":{"raw":"nothing useful here"}}}',
    '{"error":{"message":"maximum context length is 10","metadata":{"raw":5}}}',
    '{"error":{"message":"maximum context length is 10","metadata":{"raw":"[1,2]"}}}',
    '{"error":{"message":"x","metadata":{"raw":"maximum context length is 444"}}}',
    '{"error":{"metadata":{"raw":"{\\"error\\":{\\"metadata\\":{\\"raw\\":\\"maximum context length is 555\\"}}}"}}}',
    # non-dict / odd documents
    '[]', '"maximum context length is 10"', '5', 'null', 'true', '{}', '{"error":null}', '{"error":5}', '{"error":[]}', '{"error":{}}',
    '{"error":{"message":null}}', '{"error":{"message":["maximum context length is 10"]}}', '{"error":{"message":7}}',
    '{"error":{"message":{"a":"maximum context length is 10"}}}', '{"error":{"message":false,"detail":"maximum context length is 11"}}',
    '{"message":"maximum context length is 12","error":"str"}', '{"error":"str","message":"maximum context length is 13"}',
    ' {"error":{"message":"maximum context length is 14"}} ', '﻿{"error":{"message":"maximum context length is 15"}}',
    '{"error":{"message":"maximum context length is 16"}} trailing', '{"error":{"message":"maximum context length is 17"}', '{',
]


def evidence_json(e):
    return None if e is None else asdict(e)


def parse_cases():
    out = []
    for text in TEXTS:
        for body in shapes(text):
            for status in STATUSES_FULL:
                out.append((status, body))
        for status in STATUSES_SAMPLE:
            out.append((status, json.dumps({'error': {'message': text}})))
    for body in EXTRA_BODIES:
        for status in [400, 413, 422, 200, 404, 500]:
            out.append((status, body))
    seen, cases = set(), []
    for status, body in out:
        if (status, body) in seen:
            continue
        seen.add((status, body))
        try:
            res = evidence_json(cr.parse_context_error(status, body))
            cases.append({'status': status, 'body': body, 'evidence': res})
        except Exception as e:  # recorded so a reference raise is visible
            cases.append({'status': status, 'body': body, 'raises': type(e).__name__})
    return cases


ERRORS_FOR_PLAN = [
    '{"error":{"message":"maximum context length is 10000 tokens (8000 in the messages)"}}',
    '{"error":{"message":"maximum context length is 8000 tokens (8000 in the messages)"}}',
    '{"error":{"message":"maximum context length is 8000 tokens (9000 in the messages)"}}',
    '{"error":{"message":"maximum context length is 10000 tokens"}}',
    '{"error":{"message":"max_tokens must be less than or equal to 1000"}}',
    '{"error":{"message":"maximum context length is 10000 tokens (8000 in the messages); max_tokens must be at most 1500"}}',
    '{"error":{"message":"5000 input tokens"}}', '{"error":{"code":"context_length_exceeded"}}',
    '{"detail":[{"type":"less_than_equal","loc":["body","max_tokens"],"ctx":{"le":777}}]}',
    '{"details":{"type":"context_length","limit":10000,"actual":9000}}',
    '{"error":{"message":"input length and max_tokens exceed context limit: 188240 + 4000 > 190000"}}',
    '{"error":{"message":"something unrelated"}}',
]

PAYLOADS = [
    {'model': 'm', 'max_tokens': 4000, 'messages': [{'role': 'user', 'content': 'hi'}], 'future': {'a': [1, None]}},
    {'model': 'm', 'max_completion_tokens': 4000}, {'model': 'm', 'max_output_tokens': 4000, 'previous_response_id': 'r1'},
    {'model': 'm', 'max_tokens': 4000, 'max_completion_tokens': 100}, {'model': 'm'}, {'max_tokens': True}, {'max_tokens': 4000.0},
    {'max_tokens': '4000'}, {'max_tokens': 0}, {'max_tokens': -5}, {'max_tokens': None}, {'max_tokens': 1}, {'max_tokens': 2000},
    {'max_tokens': 2001}, {'max_tokens': 1999}, {'max_tokens': 4000, 'min_tokens': 1500}, {'max_tokens': 4000, 'min_tokens': 2000},
    {'max_tokens': 4000, 'min_new_tokens': '1900'}, {'max_tokens': 4000, 'reasoning_budget': 1999},
    {'max_tokens': 4000, 'reasoning_budget': 2000}, {'max_tokens': 4000, 'max_thinking_tokens': 3000},
    {'max_tokens': 4000, 'thinking': {'budget_tokens': 2500}}, {'max_tokens': 4000, 'thinking': {'budget_tokens': 100}},
    {'max_tokens': 4000, 'reasoning': {'max_tokens': 2000}}, {'max_tokens': 4000, 'reasoning': {'budget_tokens': 1000, 'max_tokens': 1999}},
    {'max_tokens': 4000, 'thinking': 'x'}, {'max_tokens': 4000, 'chat_template_kwargs': {'reasoning_budget': 2500}},
    {'max_tokens': 4000, 'chat_template_kwargs': {'thinking_budget': 2000}},
    {'max_tokens': 4000, 'chat_template_kwargs': {'max_thinking_tokens': 5}}, {'max_tokens': 4000, 'chat_template_kwargs': 'x'},
    {'max_tokens': 4000, 'min_tokens': True, 'reasoning_budget': 'abc'}, {'max_tokens': 4000, 'chat_template_kwargs': {}},
    {'max_tokens': 4000, 'stream': True, 'tools': [{'type': 'function'}], 'previous_response_id': 'p', 'input': [1, 2]},
]


def plan_cases():
    out = []
    for body in ERRORS_FOR_PLAN:
        for i, payload in enumerate(PAYLOADS):
            for attempted in (False, True):
                original = json.dumps(payload)
                try:
                    plan = cr.plan_context_recovery(payload, 400, body, attempted=attempted)
                    case = {'error': body, 'payload': payload, 'attempted': attempted, 'action': plan.action,
                            'evidence': evidence_json(plan.evidence), 'retry': plan.retry_payload}
                    assert json.dumps(payload) == original, 'reference mutated the payload'
                except Exception as e:
                    case = {'error': body, 'payload': payload, 'attempted': attempted, 'raises': type(e).__name__}
                out.append(case)
    return out


json.dump({'parse': parse_cases(), 'plan': plan_cases()}, sys.stdout, ensure_ascii=False, separators=(',', ':'))

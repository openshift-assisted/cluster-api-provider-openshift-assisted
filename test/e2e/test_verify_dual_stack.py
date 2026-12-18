#!/usr/bin/env python3
"""Offline checks for the dual-stack workload verifier.

Feeds known-good and deliberately broken snapshots to test/e2e/verify_dual_stack.py
and asserts exit codes. No cluster, credentials or network access required.
"""
import json
import subprocess
import sys
import unittest
from pathlib import Path

import yaml

REPO_ROOT = Path(__file__).resolve().parents[2]
VERIFIER = REPO_ROOT / 'test' / 'e2e' / 'verify_dual_stack.py'
PROFILE = yaml.safe_load(
    (REPO_ROOT / 'test' / 'playbooks' / 'vars' / 'dual_stack.yaml').read_text())['dual_stack_profile']

def run_verifier(check, payload):
    proc = subprocess.run(
        [sys.executable, str(VERIFIER), check, '--profile-json', json.dumps(PROFILE)],
        input=json.dumps(payload),
        capture_output=True,
        text=True,
        check=False,
    )
    return proc

def good_node(index, control_plane=True):
    labels = {'node-role.kubernetes.io/control-plane': ''} if control_plane \
        else {'node-role.kubernetes.io/worker': ''}
    return {
        'metadata': {'name': 'test-multinode-node%d' % index, 'labels': labels},
        'status': {
            'conditions': [{'type': 'Ready', 'status': 'True'}],
            'addresses': [
                {'type': 'InternalIP', 'address': '192.168.222.3%d' % index},
                {'type': 'InternalIP', 'address': 'fd42:ca90:a::10%d' % index},
            ],
        },
    }

def good_nodes():
    return {
        'kind': 'List',
        'apiVersion': 'v1',
        'items': [good_node(index, index <= 3) for index in range(1, 6)],
    }

def good_aci():
    return {
        'spec': {
            'networking': {
                'machineNetwork': [{'cidr': '192.168.222.0/24'},
                                   {'cidr': 'fd42:ca90:a::/64'}],
                'clusterNetwork': [
                    {'cidr': '172.18.0.0/20', 'hostPrefix': 23},
                    {'cidr': 'fd42:ca90:b::/48', 'hostPrefix': 64},
                ],
                'serviceNetwork': ['10.96.0.0/12', 'fd42:ca90:c::/112'],
                'networkType': 'OVNKubernetes',
            },
            'apiVIPs': ['192.168.222.40', 'fd42:ca90:a::40'],
            'ingressVIPs': ['192.168.222.41', 'fd42:ca90:a::41'],
        },
    }

def good_network():
    return {
        'spec': {'networkType': 'OVNKubernetes'},
        'status': {
            'clusterNetwork': [
                {'cidr': '172.18.0.0/20', 'hostPrefix': 23},
                {'cidr': 'fd42:ca90:b::/48', 'hostPrefix': 64},
            ],
            'serviceNetwork': ['10.96.0.0/12', 'fd42:ca90:c::/112'],
            'networkType': 'OVNKubernetes',
        },
    }

def good_service():
    return {
        'spec': {
            'ipFamilyPolicy': 'RequireDualStack',
            'ipFamilies': ['IPv4', 'IPv6'],
            'clusterIPs': ['10.96.0.100', 'fd42:ca90:c::100'],
        },
    }

def mutate(payload, fn):
    cloned = json.loads(json.dumps(payload))
    fn(cloned)
    return cloned

class TestDualStackVerification(unittest.TestCase):
    def assert_ok(self, check, payload):
        proc = run_verifier(check, payload)
        self.assertEqual(proc.returncode, 0,
                         'expected success, got rc=%d\nstdout=%s\nstderr=%s' % (
                             proc.returncode, proc.stdout, proc.stderr))

    def assert_bad(self, check, payload, needle=None):
        proc = run_verifier(check, payload)
        self.assertNotEqual(proc.returncode, 0,
                            'expected failure, got rc=0\nstdout=%s' % proc.stdout)
        if needle is not None:
            self.assertIn(needle, proc.stderr)

    # known-good snapshots
    def test_aci_ok(self):
        self.assert_ok('aci', good_aci())

    def test_network_ok(self):
        self.assert_ok('network', good_network())

    def test_nodes_ok(self):
        self.assert_ok('nodes', good_nodes())

    def test_nodes_bare_list_ok(self):
        self.assert_ok('nodes', good_nodes()['items'])

    def test_service_ok(self):
        self.assert_ok('service', good_service())

    # ACI mutations
    def test_aci_swapped_service_families(self):
        self.assert_bad('aci', mutate(good_aci(), lambda d: d['spec']['networking'].update(
            serviceNetwork=['fd42:ca90:c::/112', '10.96.0.0/12'])), 'serviceNetwork')

    def test_aci_missing_secondary_vip(self):
        self.assert_bad('aci', mutate(good_aci(), lambda d: d['spec'].update(
            apiVIPs=['192.168.222.40'])), 'apiVIPs')

    def test_aci_wrong_host_prefix(self):
        self.assert_bad('aci', mutate(good_aci(), lambda d: d['spec']['networking']
                                      ['clusterNetwork'][1].update(hostPrefix=63)), 'hostPrefix')

    def test_aci_missing_ingress_v6(self):
        self.assert_bad('aci', mutate(good_aci(), lambda d: d['spec'].update(
            ingressVIPs=['192.168.222.41'])), 'ingressVIPs')

    def test_aci_openshiftsdn(self):
        self.assert_bad('aci', mutate(good_aci(), lambda d: d['spec']['networking'].update(
            networkType='OpenShiftSDN')), 'networkType')

    def test_aci_machine_network_missing_v6(self):
        self.assert_bad('aci', mutate(good_aci(), lambda d: d['spec']['networking'].update(
            machineNetwork=[{'cidr': '192.168.222.0/24'}])), 'machineNetwork')

    # workload Network mutations
    def test_network_swapped_service_families(self):
        self.assert_bad('network', mutate(good_network(), lambda d: d['status'].update(
            serviceNetwork=['fd42:ca90:c::/112', '10.96.0.0/12'])), 'serviceNetwork')

    def test_network_wrong_prefix(self):
        self.assert_bad('network', mutate(good_network(), lambda d: d['status']
                                          ['clusterNetwork'][1].update(hostPrefix=63)), 'hostPrefix')

    def test_network_single_stack(self):
        self.assert_bad('network', mutate(good_network(), lambda d: d['status'].update(
            clusterNetwork=[{'cidr': '172.18.0.0/20', 'hostPrefix': 23}])), 'clusterNetwork')

    # nodes mutations
    def test_nodes_empty(self):
        self.assert_bad('nodes', {'kind': 'List', 'apiVersion': 'v1', 'items': []}, 'nodes')

    def test_nodes_only_three_ready(self):
        self.assert_bad('nodes', mutate(good_nodes(), lambda d: d.update(items=d['items'][:3])), 'Ready')

    def test_nodes_one_not_ready_worker(self):
        def break_worker(d):
            d['items'][3]['status']['conditions'][0]['status'] = 'False'
        self.assert_bad('nodes', mutate(good_nodes(), break_worker), 'Ready')

    def test_nodes_duplicate_ipv6_across_nodes(self):
        def dupe(d):
            d['items'][4]['status']['addresses'].append(
                {'type': 'InternalIP', 'address': 'fd42:ca90:a::101'})
        self.assert_bad('nodes', mutate(good_nodes(), dupe), 'duplicate')

    def test_nodes_link_local_only(self):
        def link_local(d):
            for node in d['items']:
                node['status']['addresses'][1]['address'] = 'fe80::' + node['status']['addresses'][1]['address'].split('::')[-1]
        self.assert_bad('nodes', mutate(good_nodes(), link_local), 'fd42:ca90:a::')

    def test_nodes_vip_as_internal_ip(self):
        def vip(d):
            d['items'][0]['status']['addresses'].append(
                {'type': 'InternalIP', 'address': '192.168.222.40'})
        self.assert_bad('nodes', mutate(good_nodes(), vip), 'VIP')

    def test_nodes_wrong_role_split(self):
        def swap_role(d):
            d['items'][3]['metadata']['labels'] = {'node-role.kubernetes.io/control-plane': ''}
            d['items'][3]['metadata']['labels'].pop('node-role.kubernetes.io/worker', None)
        self.assert_bad('nodes', mutate(good_nodes(), swap_role), 'control-plane')

    # service mutations
    def test_service_swapped_families(self):
        self.assert_bad('service', mutate(good_service(), lambda d: d['spec'].update(
            ipFamilies=['IPv6', 'IPv4'])), 'ipFamilies')

    def test_service_single_allocated_ip(self):
        self.assert_bad('service', mutate(good_service(), lambda d: d['spec'].update(
            clusterIPs=['10.96.0.100'])), 'clusterIPs')

    def test_service_wrong_policy(self):
        self.assert_bad('service', mutate(good_service(), lambda d: d['spec'].update(
            ipFamilyPolicy='SingleStack')), 'ipFamilyPolicy')

    def test_service_v6_ip_outside_service_network(self):
        self.assert_bad('service', mutate(good_service(), lambda d: d['spec'].update(
            clusterIPs=['10.96.0.100', 'fd42:ca90:a::100'])), 'clusterIPs')

    def test_network_malformed_cluster_network_entries(self):
        def break_entries(d):
            d['status']['clusterNetwork'] = [{'cidr': '172.18.0.0/20', 'hostPrefix': 23}, 'garbage']
        self.assert_bad('network', mutate(good_network(), break_entries), 'clusterNetwork')

    def test_aci_malformed_cluster_network_entries(self):
        def break_entries(d):
            d['spec']['networking']['clusterNetwork'] = [{'cidr': '172.18.0.0/20', 'hostPrefix': 23}, 42]
        self.assert_bad('aci', mutate(good_aci(), break_entries), 'clusterNetwork')


if __name__ == '__main__':
    unittest.main()

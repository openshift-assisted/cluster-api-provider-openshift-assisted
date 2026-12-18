#!/usr/bin/env python3
"""Dual-stack verification for the CAPOA bare-metal e2e workload.

Reads one Kubernetes JSON document on stdin (a single object, a
{"items": [...]} List, or a bare array) and checks it against the
dual-stack profile from test/playbooks/vars/dual_stack.yaml.

Usage: verify_dual_stack.py CHECK --profile-json JSON

CHECK is one of: aci, network, nodes, service.
Exits 0 with a concise non-secret observation on success; exits 1 with the
mismatched field on stderr otherwise. Never prints credentials.
"""
import argparse
import ipaddress
import json
import sys

EXPECTED_NETWORK_TYPE = 'OVNKubernetes'


def fail(message):
    print('FATAL: %s' % message, file=sys.stderr)
    sys.exit(1)


def load_json(text, what):
    try:
        return json.loads(text)
    except json.JSONDecodeError as exc:
        fail('%s: invalid JSON: %s' % (what, exc))


def require(cond, message):
    if not cond:
        fail(message)


def parse_profile(text):
    profile = load_json(text, '--profile-json')
    required = ('machine_cidrs', 'pod_cidrs', 'service_cidrs', 'api_vips',
                'ingress_vips', 'gateways', 'pod_host_prefixes', 'node_v6_base')
    missing = [key for key in required if key not in profile]
    require(not missing, '--profile-json: missing keys: %s' % ', '.join(missing))
    require(len(profile['machine_cidrs']) == 2, 'machine_cidrs: expected 2 ordered entries')
    require(len(profile['pod_cidrs']) == 2, 'pod_cidrs: expected 2 ordered entries')
    require(len(profile['service_cidrs']) == 2, 'service_cidrs: expected 2 ordered entries')
    require(len(profile['pod_host_prefixes']) == 2, 'pod_host_prefixes: expected 2 ordered entries')
    return profile


def items_of(doc, what):
    if isinstance(doc, list):
        return doc
    require(isinstance(doc, dict), '%s: expected a JSON object, got %s' % (what, type(doc).__name__))
    if doc.get('kind') == 'List' or 'items' in doc:
        items = doc.get('items')
        require(isinstance(items, list), '%s: "items" is not a list' % what)
        return items
    return [doc]


def networks_of(cidrs, what):
    nets = []
    for cidr in cidrs:
        try:
            nets.append(ipaddress.ip_network(cidr))
        except ValueError:
            fail('%s: %r is not a valid CIDR' % (what, cidr))
    return nets


def ips_of(addrs, what):
    ips = []
    for addr in addrs:
        try:
            ips.append(ipaddress.ip_address(addr))
        except ValueError:
            fail('%s: %r is not a valid IP address' % (what, addr))
    return ips


def same_networks(actual, expected):
    return [ipaddress.ip_network(str(n)) for n in actual] == list(expected)


def check_vips(spec, profile, errors):
    for field, key in (('apiVIPs', 'api_vips'), ('ingressVIPs', 'ingress_vips')):
        expected = profile[key]
        actual = spec.get(field)
        if actual is None:
            errors.append('%s: missing (expected %s)' % (field, expected))
            continue
        try:
            got = [str(ipaddress.ip_address(ip)) for ip in actual]
        except ValueError:
            errors.append('%s: unparsable address in %s' % (field, actual))
            continue
        want = [str(ipaddress.ip_address(ip)) for ip in expected]
        if got != want:
            errors.append('%s: expected %s, got %s' % (field, want, got))


def check_networking(networking, profile, errors, prefix):
    machine = networking.get('machineNetwork') or []
    machine_cidrs = [entry.get('cidr') for entry in machine if isinstance(entry, dict)]
    if len(machine_cidrs) != len(machine):
        errors.append('%smachineNetwork: entries must be {"cidr": ...} objects, got %r' % (prefix, machine))
    try:
        got_machine = networks_of(machine_cidrs, '%smachineNetwork' % prefix)
    except SystemExit:
        got_machine = None
        errors.append('%smachineNetwork: unparsable CIDRs in %r' % (prefix, machine_cidrs))
    if got_machine is not None and not same_networks(got_machine, networks_of(profile['machine_cidrs'], 'machine_cidrs')):
        errors.append('%smachineNetwork: expected %s, got %s' % (prefix, profile['machine_cidrs'], machine_cidrs))

    cluster = networking.get('clusterNetwork') or []
    pod_cidrs = networks_of(profile['pod_cidrs'], 'pod_cidrs')
    if any(not isinstance(entry, dict) for entry in cluster):
        errors.append('%sclusterNetwork: entries must be {"cidr": ..., "hostPrefix": ...} objects, got %r' % (prefix, cluster))
        cluster = [entry for entry in cluster if isinstance(entry, dict)]
    if [entry.get('cidr') for entry in cluster] != [str(n) for n in pod_cidrs]:
        errors.append('%sclusterNetwork: expected CIDRs %s in order, got %s' % (
            prefix, [str(n) for n in pod_cidrs], [entry.get('cidr') if isinstance(entry, dict) else entry for entry in cluster]))
    else:
        prefixes = [entry.get('hostPrefix') for entry in cluster]
        expected_prefixes = profile['pod_host_prefixes']
        if prefixes != expected_prefixes:
            errors.append('%sclusterNetwork: hostPrefix expected %s, got %s' % (prefix, expected_prefixes, prefixes))

    services = networking.get('serviceNetwork') or []
    service_cidrs = networks_of(profile['service_cidrs'], 'service_cidrs')
    try:
        got_services = networks_of(services, '%sserviceNetwork' % prefix)
    except SystemExit:
        got_services = None
        errors.append('%sserviceNetwork: unparsable CIDRs in %r' % (prefix, services))
    if got_services is not None and not same_networks(got_services, service_cidrs):
        errors.append('%sserviceNetwork: expected %s, got %s' % (prefix, profile['service_cidrs'], services))

    network_type = networking.get('networkType')
    if network_type != EXPECTED_NETWORK_TYPE:
        errors.append('%snetworkType: expected %s, got %r' % (prefix, EXPECTED_NETWORK_TYPE, network_type))


def check_aci(doc, profile):
    require(isinstance(doc, dict), 'aci: expected a JSON object')
    spec = doc.get('spec')
    require(isinstance(spec, dict), 'aci: missing spec')
    networking = spec.get('networking')
    require(isinstance(networking, dict), 'aci: missing spec.networking')

    errors = []
    check_networking(networking, profile, errors, 'networking.')
    check_vips(spec, profile, errors)

    if errors:
        fail('\n'.join('aci: %s' % e for e in errors))
    print('aci: machineNetwork=%s clusterNetwork=%s/%s serviceNetwork=%s networkType=%s apiVIPs=%s ingressVIPs=%s verified' % (
        profile['machine_cidrs'], profile['pod_cidrs'],
        profile['pod_host_prefixes'], profile['service_cidrs'],
        EXPECTED_NETWORK_TYPE, profile['api_vips'], profile['ingress_vips']))


def check_network(doc, profile):
    require(isinstance(doc, dict), 'network: expected a JSON object')
    status = doc.get('status') if isinstance(doc.get('status'), dict) else {}
    spec = doc.get('spec') if isinstance(doc.get('spec'), dict) else {}

    cluster_network = status.get('clusterNetwork', spec.get('clusterNetwork'))
    service_network = status.get('serviceNetwork', spec.get('serviceNetwork'))
    network_type = status.get('networkType', spec.get('networkType'))

    errors = []
    require(cluster_network is not None, 'network: missing clusterNetwork in status and spec')
    require(service_network is not None, 'network: missing serviceNetwork in status and spec')
    fake = {'machineNetwork': [{'cidr': c} for c in profile['machine_cidrs']],
            'clusterNetwork': cluster_network,
            'serviceNetwork': service_network,
            'networkType': network_type}
    check_networking(fake, profile, errors, '')

    if errors:
        fail('\n'.join('network: %s' % e for e in errors))
    print('network: clusterNetwork=%s/%s serviceNetwork=%s networkType=%s verified' % (
        profile['pod_cidrs'], profile['pod_host_prefixes'],
        profile['service_cidrs'], EXPECTED_NETWORK_TYPE))


def internal_ips(node):
    addresses = node.get('status', {}).get('addresses', [])
    return [entry.get('address') for entry in addresses
            if isinstance(entry, dict) and entry.get('type') == 'InternalIP']


def ready_status(node):
    for condition in node.get('status', {}).get('conditions', []):
        if isinstance(condition, dict) and condition.get('type') == 'Ready':
            return condition.get('status')
    return None


def is_control_plane(node):
    labels = node.get('metadata', {}).get('labels', {})
    return any(label.startswith('node-role.kubernetes.io/control-plane') or
               label.startswith('node-role.kubernetes.io/master')
               for label in labels)


def check_nodes(doc, profile):
    items = items_of(doc, 'nodes')
    require(len(items) > 0, 'nodes: no nodes found')

    ready = [node for node in items if ready_status(node) == 'True']
    not_ready = [node.get('metadata', {}).get('name', '<unnamed>') for node in items
                 if ready_status(node) != 'True']
    if len(ready) != 5:
        fail('nodes: expected exactly 5 Ready Nodes, got %d (not Ready: %s)' % (
            len(ready), ', '.join(sorted(not_ready)) or '<none>'))

    names = [node.get('metadata', {}).get('name', '<unnamed>') for node in ready]
    require(len(set(names)) == 5, 'nodes: duplicate node names: %s' % sorted(names))

    control_planes = [node for node in ready if is_control_plane(node)]
    workers = [node for node in ready if not is_control_plane(node)]
    if len(control_planes) != 3 or len(workers) != 2:
        fail('nodes: expected 3 control-plane and 2 worker nodes, got %d control-plane and %d worker' % (
            len(control_planes), len(workers)))

    machine_v4, machine_v6 = networks_of(profile['machine_cidrs'], 'machine_cidrs')
    reserved = set(profile['api_vips']) | set(profile['ingress_vips'])

    seen = {}
    for node in ready:
        name = node.get('metadata', {}).get('name', '<unnamed>')
        parsed = ips_of(internal_ips(node), 'nodes: %s' % name)
        v4 = [ip for ip in parsed
              if isinstance(ip, ipaddress.IPv4Address) and ip in machine_v4]
        v6 = [ip for ip in parsed
              if isinstance(ip, ipaddress.IPv6Address) and ip in machine_v6]
        if not v4:
            fail('nodes: %s has no InternalIP in machine network %s (got: %s)' % (
                name, machine_v4, ', '.join(str(ip) for ip in parsed) or '<none>'))
        if not v6:
            fail('nodes: %s has no InternalIP in machine network %s (got: %s)' % (
                name, machine_v6, ', '.join(str(ip) for ip in parsed) or '<none>'))

        paired = None
        for addr in v4:
            index = int(str(addr).rsplit('.', 1)[1]) - 30
            if 1 <= index <= 7:
                expected_v6 = ipaddress.IPv6Address('%s%d' % (profile['node_v6_base'], index))
                if expected_v6 in v6:
                    paired = (addr, expected_v6)
                    break
        if paired is None:
            fail('nodes: %s has no .31-.37/::101-::107 index pair (v4: %s, v6: %s)' % (
                name, [str(a) for a in v4], [str(a) for a in v6]))

        for addr in parsed:
            key = str(addr)
            if key in reserved:
                fail('nodes: %s reports reserved VIP %s as an InternalIP' % (name, key))
            if key in seen:
                fail('nodes: duplicate InternalIP %s on %s and %s' % (key, seen[key], name))
            seen[key] = name

    print('nodes: 5 Ready Nodes (3 control-plane, 2 workers), machine networks %s + %s, VIPs excluded verified' % (
        machine_v4, machine_v6))


def check_service(doc, profile):
    require(isinstance(doc, dict), 'service: expected a JSON object')
    spec = doc.get('spec')
    require(isinstance(spec, dict), 'service: missing spec')

    errors = []
    policy = spec.get('ipFamilyPolicy')
    if policy != 'RequireDualStack':
        errors.append('ipFamilyPolicy: expected RequireDualStack, got %r' % policy)
    families = spec.get('ipFamilies')
    if families != ['IPv4', 'IPv6']:
        errors.append('ipFamilies: expected ["IPv4", "IPv6"], got %r' % (families,))
    cluster_ips = spec.get('clusterIPs') or []
    service_v4, service_v6 = networks_of(profile['service_cidrs'], 'service_cidrs')
    try:
        parsed = ips_of(cluster_ips, 'service: clusterIPs')
    except SystemExit:
        parsed = None
        errors.append('clusterIPs: unparsable addresses in %r' % (cluster_ips,))
    if parsed is not None:
        v4 = [ip for ip in parsed if isinstance(ip, ipaddress.IPv4Address)]
        v6 = [ip for ip in parsed if isinstance(ip, ipaddress.IPv6Address)]
        if len(parsed) != 2 or len(v4) != 1 or len(v6) != 1:
            errors.append('clusterIPs: expected one IPv4 and one IPv6 address, got %s' % cluster_ips)
        else:
            if v4[0] not in service_v4:
                errors.append('clusterIPs: %s is outside the IPv4 service network %s' % (v4[0], service_v4))
            if v6[0] not in service_v6:
                errors.append('clusterIPs: %s is outside the IPv6 service network %s' % (v6[0], service_v6))

    if errors:
        fail('\n'.join('service: %s' % e for e in errors))
    print('service: ipFamilyPolicy=RequireDualStack ipFamilies=[IPv4, IPv6] clusterIPs=%s verified' % cluster_ips)


CHECKS = {
    'aci': check_aci,
    'network': check_network,
    'nodes': check_nodes,
    'service': check_service,
}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('check', choices=sorted(CHECKS))
    parser.add_argument('--profile-json', required=True, help='dual-stack profile mapping as JSON')
    args = parser.parse_args()

    profile = parse_profile(args.profile_json)
    document = load_json(sys.stdin.read(), args.check)
    CHECKS[args.check](document, profile)


if __name__ == '__main__':
    main()

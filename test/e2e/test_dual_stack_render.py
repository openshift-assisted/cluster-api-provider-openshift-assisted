#!/usr/bin/env python3
"""Offline render checks for the libvirt `bmh` network definitions.

Renders the real Jinja templates from test/e2e/libvirt with the same
trimming Ansible uses (trim_blocks=True, lstrip_blocks=False,
keep_trailing_newline=False) and StrictUndefined, then parses the result
as XML. No remote host is required.
"""
import unittest
import xml.etree.ElementTree as ET
from pathlib import Path

import jinja2
import yaml

REPO_ROOT = Path(__file__).resolve().parents[2]
LIBVIRT_DIR = REPO_ROOT / 'test' / 'e2e' / 'libvirt'
DUAL_STACK_VARS = REPO_ROOT / 'test' / 'playbooks' / 'vars' / 'dual_stack.yaml'

DNSMASQ_NS = 'http://libvirt.org/schemas/network/dnsmasq/1.0'

INITIAL_TEMPLATE = 'network-bmh-onlynameserver.xml.j2'
FINAL_TEMPLATE = 'network-bmh.xml.j2'

PROFILE = yaml.safe_load(DUAL_STACK_VARS.read_text())['dual_stack_profile']

V4_GATEWAY, V6_GATEWAY = PROFILE['gateways']
V4_NETMASK = '255.255.255.0'
V6_PREFIX = PROFILE['machine_cidrs'][1].split('/')[1]
V4_API_VIP, V6_API_VIP = PROFILE['api_vips']
V4_INGRESS_VIP, V6_INGRESS_VIP = PROFILE['ingress_vips']
ASSISTED_LB = '10.89.0.100'
HOST_DNS = ['203.0.113.10', '203.0.113.11']


def render(template_name, cluster_topology='multinode', cluster_ip_family=None,
           host_dns_servers=HOST_DNS, loadbalancer_ip=ASSISTED_LB):
    source = (LIBVIRT_DIR / template_name).read_text()
    env = jinja2.Environment(undefined=jinja2.StrictUndefined,
                             trim_blocks=True,
                             lstrip_blocks=False,
                             keep_trailing_newline=False)
    context = {
        'cluster_topology': cluster_topology,
        'host_dns_servers': host_dns_servers,
        'loadbalancer_ip': loadbalancer_ip,
        'dual_stack_profile': PROFILE,
    }
    if cluster_ip_family is not None:
        context['cluster_ip_family'] = cluster_ip_family
    return env.from_string(source).render(context)


def parse(template_name, **kwargs):
    return ET.fromstring(render(template_name, **kwargs)), render(template_name, **kwargs)


def ip_elements(root):
    return root.findall('ip')


def dhcp_ranges(root):
    return [(r.get('start'), r.get('end')) for ip in ip_elements(root)
            for dhcp in ip.findall('dhcp')
            for r in dhcp.findall('range')]


def dhcp_hosts(root):
    return [(h.get('mac'), h.get('name'), h.get('ip')) for ip in ip_elements(root)
            for dhcp in ip.findall('dhcp')
            for h in dhcp.findall('host')]


def dnsmasq_values(root):
    options = root.find(f'{{{DNSMASQ_NS}}}options')
    if options is None:
        return []
    return [o.get('value') for o in options.findall(f'{{{DNSMASQ_NS}}}option')]


def in_dynamic_range(ip, ranges):
    from ipaddress import IPv4Address
    addr = IPv4Address(ip)
    return any(IPv4Address(start) <= addr <= IPv4Address(end) for start, end in ranges)


class TestLibvirtRender(unittest.TestCase):
    def check_ipv4_stage(self, root, topology):
        ips = ip_elements(root)
        self.assertEqual(len(ips), 1, 'expected exactly one <ip> element')
        self.assertEqual(ips[0].get('address'), V4_GATEWAY)
        self.assertEqual(ips[0].get('netmask'), V4_NETMASK)
        self.assertEqual(ips[0].get('family'), None)
        self.assertEqual(dhcp_ranges(root), [('192.168.222.2', '192.168.222.254')])
        self.assertNotIn(V6_GATEWAY, [i.get('address') for i in ips])

    def check_dual_stage(self, root):
        ips = ip_elements(root)
        self.assertEqual(len(ips), 2, 'expected one IPv4 and one IPv6 <ip> element')
        by_family = {i.get('family') or 'ipv4': i for i in ips}
        self.assertEqual(by_family['ipv4'].get('address'), V4_GATEWAY)
        self.assertEqual(by_family['ipv6'].get('address'), V6_GATEWAY)
        self.assertEqual(by_family['ipv6'].get('prefix'), V6_PREFIX)
        self.assertIsNone(by_family['ipv6'].find('dhcp'), 'no DHCPv6 range expected')
        self.assertEqual(dhcp_ranges(root), [('192.168.222.2', '192.168.222.39'),
                                             ('192.168.222.42', '192.168.222.254')])

    def test_both_stages(self):
        for template in (INITIAL_TEMPLATE, FINAL_TEMPLATE):
            for topology in ('sno', 'multinode'):
                for mode in ('unset', 'ipv4'):
                    with self.subTest(template=template, topology=topology, mode=mode):
                        family = None if mode == 'unset' else 'ipv4'
                        root, _ = parse(template, cluster_topology=topology,
                                        cluster_ip_family=family)
                        self.check_ipv4_stage(root, topology)
                with self.subTest(template=template, topology='multinode', mode='dual-stack'):
                    root, _ = parse(template, cluster_topology='multinode',
                                    cluster_ip_family='dual-stack')
                    self.check_dual_stage(root)

        # unset and explicit ipv4 render identically
        for template in (INITIAL_TEMPLATE, FINAL_TEMPLATE):
            for topology in ('sno', 'multinode'):
                with self.subTest(template=template, topology=topology, mode='unset-equals-ipv4'):
                    self.assertEqual(render(template, cluster_topology=topology),
                                     render(template, cluster_topology=topology,
                                            cluster_ip_family='ipv4'))

        # MAC reservation and VIP placement, final stage
        for mode in ('unset', 'ipv4', 'dual-stack'):
            with self.subTest(template=FINAL_TEMPLATE, topology='multinode', mode=mode):
                family = None if mode == 'unset' else mode
                root, _ = parse(FINAL_TEMPLATE, cluster_topology='multinode',
                                cluster_ip_family=family)
                hosts = dict((mac, ip) for mac, _, ip in dhcp_hosts(root))
                self.assertEqual(hosts.get('00:60:2f:31:81:01'), '192.168.222.31')
                self.assertEqual(hosts.get('00:60:2f:31:81:07'), '192.168.222.37')
                ranges = dhcp_ranges(root)
                # IPv4 mode keeps the legacy single range; only dual-stack
                # splits the range so the VIPs are reserved
                if mode == 'dual-stack':
                    for vip in ('192.168.222.40', '192.168.222.41'):
                        self.assertFalse(in_dynamic_range(vip, ranges),
                                         f'VIP {vip} leaks into a dynamic range')
                # per-family reservations stay IPv4; no v6 leases are defined
                self.assertFalse(any(':' in h[2] for h in dhcp_hosts(root)))

        # SNO node reservation stays .31 in ipv4 modes
        for mode in ('unset', 'ipv4'):
            with self.subTest(template=FINAL_TEMPLATE, topology='sno', mode=mode):
                family = None if mode == 'unset' else 'ipv4'
                root, _ = parse(FINAL_TEMPLATE, cluster_topology='sno',
                                cluster_ip_family=family)
                hosts = dict((mac, ip) for mac, _, ip in dhcp_hosts(root))
                self.assertEqual(hosts.get('00:60:2f:31:81:01'), '192.168.222.31')

    def test_final_dns(self):
        multinode_options = dnsmasq_values(parse(FINAL_TEMPLATE,
                                                 cluster_topology='multinode')[0])
        sno_options = dnsmasq_values(parse(FINAL_TEMPLATE,
                                           cluster_topology='sno')[0])

        # ipv4 multinode: original A records, no v6 workload addresses
        for expected in (f'address=/api.test-multinode.lab.home/{V4_API_VIP}',
                         f'address=/api-int.test-multinode.lab.home/{V4_API_VIP}',
                         f'address=/.apps.test-multinode.lab.home/{V4_INGRESS_VIP}'):
            self.assertIn(expected, multinode_options)
        self.assertFalse(any(V6_API_VIP in v or V6_INGRESS_VIP in v for v in multinode_options))

        # ipv4 sno: node .31 records
        for expected in ('address=/api.test-sno.lab.home/192.168.222.31',
                         'address=/api-int.test-sno.lab.home/192.168.222.31',
                         'address=/.apps.test-sno.lab.home/192.168.222.31'):
            self.assertIn(expected, sno_options)

        # Assisted FQDNs always point at the IPv4 load balancer, never at v6
        for options in (multinode_options, sno_options):
            for fqdn in ('assisted-service.assisted-installer.com',
                         'assisted-image.assisted-installer.com'):
                v4 = f'address=/{fqdn}/{ASSISTED_LB}'
                self.assertIn(v4, options)
                self.assertFalse(any(fqdn in v and ':' in v.rsplit('/', 1)[-1]
                                     for v in options),
                                 f'Assisted FQDN {fqdn} unexpectedly has a v6 record')

        # recursive DNS servers are preserved
        for dns in HOST_DNS:
            self.assertIn(f'server={dns}', multinode_options)

        # dual-stack final stage: paired A and AAAA records
        root, xml_text = parse(FINAL_TEMPLATE, cluster_topology='multinode',
                               cluster_ip_family='dual-stack')
        dual_options = dnsmasq_values(root)
        for name, v4, v6 in (('api', V4_API_VIP, V6_API_VIP),
                             ('api-int', V4_API_VIP, V6_API_VIP)):
            self.assertIn(f'address=/{name}.test-multinode.lab.home/{v4}', dual_options)
            self.assertIn(f'address=/{name}.test-multinode.lab.home/{v6}', dual_options)
        self.assertIn(f'address=/.apps.test-multinode.lab.home/{V4_INGRESS_VIP}', dual_options)
        self.assertIn(f'address=/.apps.test-multinode.lab.home/{V6_INGRESS_VIP}', dual_options)
        # Assisted FQDNs stay IPv4-only
        for fqdn in ('assisted-service.assisted-installer.com',
                     'assisted-image.assisted-installer.com'):
            self.assertIn(f'address=/{fqdn}/{ASSISTED_LB}', dual_options)
            self.assertFalse(any(fqdn in v and ':' in v.rsplit('/', 1)[-1] for v in dual_options))
        # no AAAA record for the Assisted FQDNs, workload records only paired
        self.assertIn('local=/lab.home/', dual_options)

        # initial stage: no workload records in either family
        for mode in (None, 'ipv4', 'dual-stack'):
            with self.subTest(template=INITIAL_TEMPLATE, mode=mode or 'unset'):
                family = mode
                root, _ = parse(INITIAL_TEMPLATE, cluster_topology='multinode',
                                cluster_ip_family=family)
                options = dnsmasq_values(root)
                self.assertFalse(any('address=/' in v and ('api' in v or '.apps' in v)
                                     for v in options),
                                 'initial stage must not publish workload records')
                self.assertFalse(any('assisted-' in v for v in options),
                                 'initial stage must not publish Assisted records')
                for dns in HOST_DNS:
                    self.assertIn(f'server={dns}', options)



EXAMPLE = REPO_ROOT / 'examples' / 'multinode-example.yaml.j2'
NMSTATE_TEMPLATE = (REPO_ROOT / 'test' / 'playbooks' / 'roles' /
                    'cluster_install' / 'templates' / 'dual-stack-nmstate.yaml.j2')

EXPECTED_V4 = {
    'pods': ['172.18.0.0/20'],
    'services': ['10.96.0.0/12'],
    'api_vips': ['192.168.222.40'],
    'ingress_vips': ['192.168.222.41'],
    'machine_cidrs': ['192.168.222.0/24'],
}
EXPECTED_V6 = {
    'pods': 'fd42:ca90:b::/48',
    'services': 'fd42:ca90:c::/112',
    'api_vips': 'fd42:ca90:a::40',
    'ingress_vips': 'fd42:ca90:a::41',
    'machine_cidrs': 'fd42:ca90:a::/64',
}
NETWORK_LABEL = {'capoa-e2e-network': 'test-multinode-dual-stack'}


def render_example(cluster_ip_family=None, with_profile=True):
    source = EXAMPLE.read_text()
    env = jinja2.Environment(undefined=jinja2.StrictUndefined,
                             trim_blocks=True,
                             lstrip_blocks=False,
                             keep_trailing_newline=False)
    context = {
        'pullsecret': 'cPullSecret',
        'ssh_authorized_key': 'ssh-key',
        'openshift_version': '4.20.0',
        'rhcos_checksum_url': 'https://example.com/sha256sum.txt',
        'rhcos_image_url': 'https://example.com/rhcos.qcow2',
        'cluster_topology': 'multinode',
    }
    if cluster_ip_family is not None:
        context['cluster_ip_family'] = cluster_ip_family
    if with_profile:
        context['dual_stack_profile'] = PROFILE
    return env.from_string(source).render(context)


def example_docs(rendered):
    docs = [doc for doc in yaml.safe_load_all(rendered)]
    by_kind = {}
    for doc in docs:
        by_kind.setdefault(doc['kind'], []).append(doc)
    return docs, by_kind


def render_nmstate(node_index, family='dual-stack'):
    source = NMSTATE_TEMPLATE.read_text()
    env = jinja2.Environment(undefined=jinja2.StrictUndefined,
                             trim_blocks=True,
                             lstrip_blocks=False,
                             keep_trailing_newline=False)
    context = {'node_index': node_index, 'dual_stack_profile': PROFILE}
    if family != 'dual-stack':
        context['cluster_ip_family'] = family
    return yaml.safe_load(env.from_string(source).render(context))


class TestInstallerRender(unittest.TestCase):
    def test_multinode_ipv4_unchanged(self):
        absent_render = render_example(with_profile=False)
        explicit_render = render_example('ipv4')
        self.assertEqual(absent_render, explicit_render,
                         'unset and explicit ipv4 must render identically')

        _, by_kind = example_docs(explicit_render)
        cluster = by_kind['Cluster'][0]
        self.assertEqual(cluster['spec']['clusterNetwork']['pods']['cidrBlocks'],
                         EXPECTED_V4['pods'])
        self.assertEqual(cluster['spec']['clusterNetwork']['services']['cidrBlocks'],
                         EXPECTED_V4['services'])

        metal3 = by_kind['Metal3Cluster'][0]
        self.assertEqual(metal3['spec']['controlPlaneEndpoint']['host'],
                         'test-multinode.lab.home')
        self.assertEqual(metal3['spec']['controlPlaneEndpoint']['port'], 6443)

        controlplane = by_kind['OpenshiftAssistedControlPlane'][0]
        config = controlplane['spec']['config']
        self.assertEqual(config['apiVIPs'], EXPECTED_V4['api_vips'])
        self.assertEqual(config['ingressVIPs'], EXPECTED_V4['ingress_vips'])
        self.assertNotIn('machineNetwork', config)
        self.assertNotIn('networkType', config)
        self.assertNotIn('nmStateConfigLabelSelector',
                         controlplane['spec']['openshiftAssistedConfigSpec'])

        worker_template = by_kind['OpenshiftAssistedConfigTemplate'][0]
        self.assertNotIn('nmStateConfigLabelSelector',
                         worker_template['spec']['template']['spec'])
        self.assertEqual(controlplane['spec']['replicas'], 3)
        self.assertEqual(
            by_kind['MachineDeployment'][0]['spec']['replicas'], 2)

    def test_multinode_dual_stack(self):
        docs, by_kind = example_docs(render_example('dual-stack'))

        cluster = by_kind['Cluster'][0]
        pods = cluster['spec']['clusterNetwork']['pods']['cidrBlocks']
        services = cluster['spec']['clusterNetwork']['services']['cidrBlocks']
        self.assertEqual(pods, EXPECTED_V4['pods'] + [EXPECTED_V6['pods']])
        self.assertEqual(services, EXPECTED_V4['services'] + [EXPECTED_V6['services']])
        self.assertTrue(all(isinstance(cidr, str) for cidr in pods + services))

        metal3 = by_kind['Metal3Cluster'][0]
        self.assertEqual(metal3['spec']['controlPlaneEndpoint']['host'],
                         'api.test-multinode.lab.home')
        self.assertEqual(metal3['spec']['controlPlaneEndpoint']['port'], 6443)

        controlplane = by_kind['OpenshiftAssistedControlPlane'][0]
        config = controlplane['spec']['config']
        self.assertEqual(config['apiVIPs'], EXPECTED_V4['api_vips'] + [EXPECTED_V6['api_vips']])
        self.assertEqual(config['ingressVIPs'], EXPECTED_V4['ingress_vips'] + [EXPECTED_V6['ingress_vips']])
        self.assertTrue(all(isinstance(vip, str) for vip in config['apiVIPs'] + config['ingressVIPs']))
        self.assertEqual(config['machineNetwork'],
                         [{'cidr': cidr} for cidr in EXPECTED_V4['machine_cidrs']] +
                         [{'cidr': EXPECTED_V6['machine_cidrs']}])
        self.assertTrue(all(set(entry) == {'cidr'} for entry in config['machineNetwork']))
        self.assertEqual(config['networkType'], 'OVNKubernetes')

        self.assertEqual(
            controlplane['spec']['openshiftAssistedConfigSpec']['nmStateConfigLabelSelector']['matchLabels'],
            NETWORK_LABEL)
        worker_template = by_kind['OpenshiftAssistedConfigTemplate'][0]
        self.assertEqual(
            worker_template['spec']['template']['spec']['nmStateConfigLabelSelector']['matchLabels'],
            NETWORK_LABEL)

        # refs, replicas, images, secrets, port and bootstrap metadata are preserved
        self.assertEqual(controlplane['spec']['replicas'], 3)
        self.assertEqual(
            controlplane['spec']['machineTemplate']['infrastructureRef']['name'],
            'test-multinode-controlplane')
        self.assertEqual(
            by_kind['MachineDeployment'][0]['spec']['replicas'], 2)
        self.assertEqual(by_kind['Secret'][0]['metadata']['name'], 'pull-secret')
        pod_image = by_kind['Metal3MachineTemplate'][0]['spec']['template']['spec']['image']
        self.assertEqual(pod_image['format'], 'qcow2')

        # no explicit ACI: CAPOA generates it
        self.assertNotIn('AgentClusterInstall', by_kind)

        # YAML parses the v6 CIDRs as strings, not something else
        import ipaddress
        for cidr in pods + services:
            ipaddress.ip_network(cidr)

    def test_per_mac_profiles(self):
        resources = [render_nmstate(index) for index in range(1, 8)]
        for index, resource in zip(range(1, 8), resources):
            with self.subTest(node_index=index):
                self.assertEqual(resource['apiVersion'], 'agent-install.openshift.io/v1beta1')
                self.assertEqual(resource['kind'], 'NMStateConfig')
                self.assertEqual(resource['metadata']['name'], 'bmh-vm-%02x-dual-stack' % index)
                self.assertEqual(resource['metadata']['namespace'], 'test-capi')
                self.assertEqual(resource['metadata']['labels'], NETWORK_LABEL)
                self.assertEqual(resource['spec']['interfaces'],
                                 [{'name': 'bmh0',
                                    'macAddress': '00:60:2f:31:81:%02x' % index}])
                interfaces = resource['spec']['config']['interfaces']
                self.assertEqual(len(interfaces), 1)
                bmh0 = interfaces[0]
                self.assertEqual(bmh0['name'], 'bmh0')
                self.assertEqual(bmh0['type'], 'ethernet')
                self.assertEqual(bmh0['state'], 'up')
                self.assertEqual(bmh0['ipv4'], {'enabled': True, 'dhcp': True})
                self.assertEqual(bmh0['ipv6']['enabled'], True)
                self.assertEqual(bmh0['ipv6']['dhcp'], False)
                self.assertEqual(bmh0['ipv6']['autoconf'], False)
                expected_v6 = '%s%d' % (PROFILE['node_v6_base'], index)
                self.assertEqual(bmh0['ipv6']['address'],
                                 [{'ip': expected_v6, 'prefix-length': 64}])
                routes = resource['spec']['config']['routes']['config']
                self.assertEqual(routes,
                                 [{'destination': '::/0',
                                    'next-hop-address': PROFILE['gateways'][1],
                                    'next-hop-interface': 'bmh0',
                                    'table-id': 254}])

        macs = [resource['spec']['interfaces'][0]['macAddress'] for resource in resources]
        ips = [resource['spec']['config']['interfaces'][0]['ipv6']['address'][0]['ip']
               for resource in resources]
        self.assertEqual(len(set(macs)), len(macs))
        self.assertEqual(len(set(ips)), len(ips))

        # selectors on both bootstrap paths match the labels on every resource
        docs, by_kind = example_docs(render_example('dual-stack'))
        match = NETWORK_LABEL
        controlplane = by_kind['OpenshiftAssistedControlPlane'][0]
        worker_template = by_kind['OpenshiftAssistedConfigTemplate'][0]
        selectors = [
            controlplane['spec']['openshiftAssistedConfigSpec']['nmStateConfigLabelSelector']['matchLabels'],
            worker_template['spec']['template']['spec']['nmStateConfigLabelSelector']['matchLabels'],
        ]
        for selector in selectors:
            self.assertEqual(selector, match)
        for resource in resources:
            for selector in selectors:
                self.assertEqual(resource['metadata']['labels'], selector)

        # node 1 and node 7 pin the boundary addresses
        self.assertEqual(render_nmstate(1)['spec']['interfaces'][0]['macAddress'],
                         '00:60:2f:31:81:01')
        self.assertEqual(render_nmstate(7)['spec']['interfaces'][0]['macAddress'],
                         '00:60:2f:31:81:07')
        self.assertEqual(
            render_nmstate(7)['spec']['config']['interfaces'][0]['ipv6']['address'][0]['ip'],
            'fd42:ca90:a::107')

if __name__ == '__main__':
    unittest.main()

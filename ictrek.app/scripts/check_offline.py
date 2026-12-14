"""Check the actual app.tar.gz, after YAML merges, before publication."""
import sys
import tarfile
import yaml


def require(ok, message):
    if not ok:
        raise ValueError(message)


def check(archive):
    with tarfile.open(mode='r:gz', **({'fileobj': archive} if hasattr(archive, 'read') else {'name': archive})) as package:
        manifest = yaml.safe_load(package.extractfile('manifest.yml'))
        compose = yaml.safe_load(package.extractfile('docker-compose.yml'))
    validate(manifest, compose)
    # Exercise failure paths against the actual merged release configuration.
    service = next(s for s in compose['services'].values()
                   if 'storage-check:/vos-check' in s['volumes'])
    data = next(m for m in service['volumes'] if isinstance(m, dict)
                and m['target'] in ('/data', '/state', '/downloads'))
    missing = object()
    for obj, key, bad in [(service, 'privileged', True),
                          (service, 'pid', 'host'),
                          (service, 'volumes', service['volumes'] + ['/:/host']),
                          (service, 'pull_policy', 'always'),
                          (data['bind'], 'create_host_path', True)]:
        original = obj.get(key, missing)
        try:
            obj[key] = bad
            validate(manifest, compose)
        except ValueError:
            pass
        else:
            raise RuntimeError(f'negative check failed: {key}')
        finally:
            if original is missing:
                del obj[key]
            else:
                obj[key] = original


def validate(manifest, compose):
    app = manifest['id']
    require(app == 'com.ictrek.v-knock', 'unexpected app ID')
    require('storage-check' in compose.get('volumes', {}), 'missing volume witness')
    runtime = '/var/run/vos/apps/' + app
    services = compose['services']
    require(set(services) == {'v-knock-amd', 'v-knock-arm'}, 'unexpected app services')
    for name, service in services.items():
        def ensure(ok, message):
            require(ok, f'{name}: {message}')
        ensure(service.get('pull_policy') in ('missing', 'never'), 'set offline image pull policy')
        image = service['image']
        ensure('@sha256:' in image or (':' in image.split('/')[-1] and not image.endswith(':latest')),
               'pin image version')
        mounts = service.get('volumes', [])
        binds = [m for m in mounts if isinstance(m, dict) and m.get('type') == 'bind']
        transient = [m for m in binds if m['target'] == runtime]
        ensure(len(transient) == 1 and transient[0]['source'] == runtime, 'expected one matching runtime bind')
        ensure(service.get('restart') in ('always', 'unless-stopped'), 'missing restart policy')
        ensure(transient[0].get('bind', {}).get('create_host_path') is True,
               'runtime must be recoverable even for dependencies')
        ensure(not service.get('privileged') and not service.get('pid') and not service.get('cap_add'),
               'host privileges are forbidden')
        ensure(service.get('cap_drop') == ['ALL'] and service.get('read_only') is True
               and 'no-new-privileges:true' in service.get('security_opt', []), 'missing isolation')
        ensure(len(mounts) == 3 and len(binds) == 2 and not service.get('volumes_from'),
               'unexpected host mount')
        data = [m for m in binds if m['target'] == '/state']
        ensure(len(data) == 1 and data[0]['source'] == '${VOS_APP_STORAGE_PATH}/data'
               and data[0].get('bind', {}).get('create_host_path') is False,
               'missing strict data mount')
        ensure('storage-check:/vos-check' in mounts, 'missing independent witness')
        launch = service.get('entrypoint', []) + service.get('command', [])
        ensure(len(launch) > 4 and launch[:2] == ['/bin/sh', '-ec'] and '/proc/self/mountinfo' in launch[2]
               and '.vos-volume-id' in launch[2] and '/vos-check/id' in launch[2]
               and launch[4:] == ['/usr/bin/frpc', 'knock', 'app'], 'missing storage guard or launch command')
        for mount in mounts:
            source = mount.split(':', 1)[0] if isinstance(mount, str) else mount.get('source', '')
            if 'VOS_APP_STORAGE_PATH' in source or 'VOS_APP_EXPOSED_PATH' in source:
                ensure(mount in binds and mount.get('bind', {}).get('create_host_path') is False,
                       'persistent storage must not be created by Docker')


if __name__ == '__main__':
    check(sys.argv[1])
